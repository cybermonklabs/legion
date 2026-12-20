// register_plan of daemon-standin.ts as the rig runs it: a real process on a port of its own, with a
// stub Dispatch and a planted label checkout whose `label-texts.sh` is a stub of the entry. Each row
// starts its own stand-in and reads what it answered and what it wrote to its log.
import { beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { LegionErrorResponse, LegionStateResponse } from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { z } from "zod";
import { blockSchemaRead } from "./block-schema";
import {
  grant,
  lineOf,
  logLines,
  OWN_CONTRACT,
  PROJECT,
  plantLabel,
  post,
  REPO,
  register,
  type Standin,
  withStandin,
} from "./daemon-standin-harness";
import type { LaunchRole } from "./deployment-roles";
import { type DispatchBlocks, isRefusal } from "./dispatch-blocks";
import { capturedAnswer, dispatchIssue, repositoryParser } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import type { StandInFault } from "./owner-cases-contracts";
import { ReplayWrites } from "./replay-writes";
import { WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { PlanRequest } from "./scored-runs-contracts";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

setDefaultTimeout(60_000);

/** The tests' parser (repositoryParser), built or opened in this file's beforeAll under one
 *  shared PARSER_BUILD allowance for the kept-build wait and any cold Go build after a holder dies.
 *  A run that selects no row of this file builds nothing. */
let parser: DispatchBlocks;
beforeAll(
  ...rowWithLimit(() => {
    parser = repositoryParser();
  }, PARSER_BUILD)
);

const freshDir = temporaryDirectories("daemon-standin-plan");

interface SeenRequest {
  readonly method: string;
  readonly path: string;
  readonly query: string;
  readonly authorization: string | null;
}

/** A stub of the run's Dispatch that holds one plan document `artifactId` of `issue` (null: a
 *  document on no issue), at latest version `latest`, with `version`'s markdown and blocks as
 *  Dispatch's version read answers them
 *  (`GET /api/v1/artifacts/{id}/versions/{n}?blocks=true`). With `documentStatus`, the document
 *  read is refused with that status; with `versionAnswer`, the version read answers what it
 *  returns at the time of the read; with `versionHeaders`, the version read carries them. It
 *  records each request. */
function stubDispatch(document: {
  readonly artifactId: string;
  readonly issue: string | null;
  readonly latest: number;
  readonly version: number;
  readonly markdown: string;
  readonly blocks: readonly Record<string, unknown>[];
  readonly documentStatus?: number;
  readonly versionAnswer?: () => Record<string, unknown>;
  readonly versionHeaders?: Record<string, string>;
}): { readonly server: Server<undefined>; readonly url: string; readonly seen: SeenRequest[] } {
  const seen: SeenRequest[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      seen.push({
        method: request.method,
        path: url.pathname,
        query: url.search.replace(/^\?/, ""),
        authorization: request.headers.get("authorization"),
      });
      const artifact = `/api/v1/artifacts/${document.artifactId}`;
      if (request.method === "GET" && url.pathname === artifact && url.search === "") {
        if (document.documentStatus !== undefined) {
          return Response.json(
            { code: "UNAVAILABLE", error: "planted refusal of the document read" },
            { status: document.documentStatus }
          );
        }
        return Response.json({
          id: document.artifactId,
          issue_key: document.issue,
          slug: "plan-md",
          approval: { state: "draft", latest_version: document.latest },
        });
      }
      if (
        request.method === "GET" &&
        url.pathname === `${artifact}/versions/${document.version}` &&
        url.search === "?blocks=true"
      ) {
        return Response.json(
          document.versionAnswer?.() ?? {
            markdown: document.markdown,
            number: document.version,
            named: false,
            blocks: document.blocks,
          },
          { headers: document.versionHeaders }
        );
      }
      return Response.json(
        { code: "NOT_FOUND", error: `no route for ${request.method} ${url.pathname}` },
        { status: 404 }
      );
    },
  });
  return { server, url: server.url.origin, seen };
}

/** `--issues` and the file of a world whose plan document's issue (number 8) is a backlog issue
 *  the daemon records, admitted in tree number 7, the claim of the register_plan rows; so the
 *  stand-in reads no issue from Dispatch for it. */
function plannedIssue(dir: string): string[] {
  const file = path.join(dir, "issues.json");
  writeFileSync(
    file,
    JSON.stringify([
      { key: worldIssueKey(8), tree: worldIssueKey(7), phase: "admitted", status: "backlog" },
    ])
  );
  return ["--issues", file];
}

// Catches: a register_plan that answers on its own (a 200, or a body of its own), that reads the
// plan from anywhere but the run's Dispatch, that hands the entry a request in another shape than
// C2's, or that cuts a block's text by character where Dispatch's range counts bytes.
test("register_plan reads the version from Dispatch and answers what the label's check answers", async () => {
  const dir = freshDir();
  const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
  const marker = randomUUID();
  const planted = {
    status: 409,
    body: JSON.stringify({ code: "PLAN_REFUSED", error: `planted refusal ${marker}` }),
  };
  writeFileSync(path.join(entryDir, "planted-answer.json"), JSON.stringify(planted));

  const artifactId = randomUUID();
  const taskText = `Do the planted work ${marker}.\n\nThen check it.`;
  // The intro holds characters of two and three bytes, so a range read by character is off.
  const markdown = `Intro — é.\n\n:::plan_task{#rig-task steps="implementer reviewer"}\n${taskText}\n:::\n`;
  const from = Buffer.byteLength(markdown.slice(0, markdown.indexOf(":::plan_task")));
  const to = Buffer.byteLength(markdown.slice(0, markdown.lastIndexOf(":::") + 3));
  const dispatch = stubDispatch({
    artifactId,
    issue: worldIssueKey(8),
    latest: 3,
    version: 2,
    markdown,
    blocks: [
      {
        id: "rig-task",
        type: "plan_task",
        from,
        to,
        token: "sha256:a",
        attributes: [{ name: "steps", value: "implementer reviewer", kind: "string" }],
      },
    ],
  });
  const dispatchToken = fixtureSecret("dsp");
  const tokenFile = path.join(dir, "dispatch-token");
  writeFileSync(tokenFile, `${dispatchToken}\n`, { mode: 0o600 });
  const writesFile = path.join(dir, "dispatch-writes.jsonl");
  writeFileSync(writesFile, '{"fault":"kept"}\n{"write":"kept"}\n{"partial":');
  try {
    await withStandin(
      dir,
      [
        PROJECT,
        worldIssueKey(7),
        "architect",
        ...REPO,
        "admitted",
        ...plannedIssue(dir),
        "--label",
        label,
        "--dispatch",
        dispatch.url,
        tokenFile,
        "--dispatch-writes",
        writesFile,
      ],
      async (standin) => {
        const claim = await register(standin);
        const grantId = await grant(standin, claim);
        const body = { grantId, issue: worldIssueKey(8), artifactId, version: 2 };
        const response = await post(standin, "/legion/v1/plans/register", body);

        expect(response.status).toBe(planted.status);
        expect(await response.text()).toBe(planted.body);
        expect(
          PlanRequest.parse(
            JSON.parse(readFileSync(path.join(entryDir, "request-seen.json"), "utf8"))
          )
        ).toEqual({
          artifactId,
          version: 2,
          latestVersion: 3,
          blocks: [
            {
              id: "rig-task",
              type: "plan_task",
              attributes: { steps: "implementer reviewer" },
              text: taskText,
            },
          ],
        });
        expect(dispatch.seen.map(({ path: route, query }) => ({ route, query }))).toEqual([
          { route: `/api/v1/artifacts/${artifactId}`, query: "" },
          { route: `/api/v1/artifacts/${artifactId}/versions/2`, query: "blocks=true" },
        ]);
        for (const request of dispatch.seen) {
          expect(request.authorization).toBe(`Bearer ${dispatchToken}`);
        }
        expect(lineOf(standin, "/legion/v1/plans/register")).toMatchObject({
          status: planted.status,
          grantId,
          body,
        });
        expect(lineOf(standin, "/legion/v1/plans/register").dispatchWrites).toBeUndefined();
        writeFileSync(
          path.join(entryDir, "planted-answer.json"),
          JSON.stringify({ status: 200, body: "{}" })
        );
        const accepted = await post(standin, "/legion/v1/plans/register", body);
        expect(accepted.status).toBe(200);
        writeFileSync(writesFile, '{"fault":"kept"}\n{"write":"kept"}\n{"write":"late"}\n');
        expect(logLines(standin).at(-1)).toMatchObject({
          path: "/legion/v1/plans/register",
          status: 200,
          dispatchWrites: 2,
        });
      }
    );
  } finally {
    dispatch.server.stop(true);
  }
});

// Catches: a register_plan of a plan the run itself wrote answered 502 PLAN_UNREADABLE because
// the replay's Dispatch answered the version read with `?blocks=true` without its blocks, where
// Legion's daemon hands the label's check the blocks Dispatch's own route lists; or a check handed
// other blocks than the case's parser program lists of that version. The run's Dispatch here is
// the owner-cases replay stand-in, over a capture of the plan's issue, with the tests' parser.
test("register_plan of a plan the run wrote through the replay's Dispatch is answered by the label's check", async () => {
  const dir = freshDir();
  const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
  const planted = {
    status: 409,
    body: JSON.stringify({ code: "PLAN_REFUSED", error: `planted refusal ${randomUUID()}` }),
  };
  writeFileSync(path.join(entryDir, "planted-answer.json"), JSON.stringify(planted));
  const at = "2026-01-01T00:00:00Z";
  const reads = [
    capturedAnswer(
      `/api/v1/issues/${worldIssueKey(8)}`,
      dispatchIssue(worldIssueKey(8), worldIssueKey(7), { created_at: at })
    ),
    blockSchemaRead(parser.embeddedSchema()),
  ];
  const writes = new ReplayWrites(reads, { at }, parser);
  const replayDir = path.join(dir, "replay");
  mkdirSync(replayDir);
  const faults: StandInFault[] = [];
  const replay = await dispatchReplayStandIn(replayDir, {
    issueReadCounts: true,
    reads,
    withheld: [],
    at,
    session: "ses-owner",
    writes,
    onFault: (fault) => faults.push(fault),
  });
  const tokenFile = path.join(dir, "dispatch-token");
  writeFileSync(tokenFile, `${fixtureSecret("dsp")}\n`, { mode: 0o600 });
  try {
    const uploaded = await fetch(
      new URL(`/api/v1/issues/${worldIssueKey(8)}/artifacts`, replay.url),
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({
          name: "plan.md",
          content:
            '# Plan\n\nIntro — é.\n\n:::plan_task{#build steps="implementer reviewer"}\nBuild it.\n:::\n',
          actor: { kind: "session", id: "ses-owner" },
        }),
      }
    );
    expect(uploaded.status).toBe(201);
    const artifactId = z
      .object({ artifact: z.object({ id: z.string() }) })
      .parse(await uploaded.json()).artifact.id;
    const version = writes.memory.read(
      `/api/v1/artifacts/${artifactId}/versions/1`,
      new URLSearchParams()
    );
    const stored = z
      .object({ markdown: z.string() })
      .parse(JSON.parse(String(version?.body))).markdown;
    const listed = writes.memory.parser().versionBlocks(artifactId, stored);
    if (listed === undefined || isRefusal(listed))
      throw new Error("the tests' parser lists no blocks of the plan's version");
    expect(listed.blocks.map(({ id, type }) => [id, type])).toEqual([["build", "plan_task"]]);
    await withStandin(
      dir,
      [
        PROJECT,
        worldIssueKey(7),
        "architect",
        ...REPO,
        "admitted",
        ...plannedIssue(dir),
        "--label",
        label,
        "--dispatch",
        replay.url.origin,
        tokenFile,
      ],
      async (standin) => {
        const claim = await register(standin);
        const body = {
          grantId: await grant(standin, claim),
          issue: worldIssueKey(8),
          artifactId,
          version: 1,
        };
        const response = await post(standin, "/legion/v1/plans/register", body);
        expect([response.status, await response.text()]).toEqual([planted.status, planted.body]);
        expect(lineOf(standin, "/legion/v1/plans/register")).toMatchObject({
          status: planted.status,
          body,
        });
        expect(
          PlanRequest.parse(
            JSON.parse(readFileSync(path.join(entryDir, "request-seen.json"), "utf8"))
          )
        ).toEqual({
          artifactId,
          version: 1,
          latestVersion: 1,
          blocks: [
            {
              id: "build",
              type: "plan_task",
              attributes: { steps: "implementer reviewer" },
              text: "Build it.",
            },
          ],
        });
      }
    );
  } finally {
    await replay.stop(true);
  }
  expect(faults).toEqual([]);
});

// Catches: a stand-in that answers a failed check with a status of its own choosing or a 200, that
// names some other line of the entry's stderr, or that answers 200 when it was given no label or
// no Dispatch to ask.
test("register_plan answers 500 naming the entry's exit and its stderr's last line, and never 200 on its own", async () => {
  const dir = freshDir();
  const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
  const lastLine = `no --- PASS line for TestRigPlanCheck ${randomUUID()}`;
  writeFileSync(path.join(entryDir, "planted-failure.txt"), `${lastLine}\n`);
  const artifactId = randomUUID();
  const markdown = ":::plan_task{#a}\nThe task.\n:::\n";
  const dispatch = stubDispatch({
    artifactId,
    issue: worldIssueKey(8),
    latest: 1,
    version: 1,
    markdown,
    blocks: [{ id: "a", type: "plan_task", from: 0, to: markdown.length - 1, attributes: [] }],
  });
  const tokenFile = path.join(dir, "dispatch-token");
  writeFileSync(tokenFile, `${fixtureSecret("dsp")}\n`, { mode: 0o600 });
  try {
    const flags = [...plannedIssue(dir), "--label", label, "--dispatch", dispatch.url, tokenFile];
    await withStandin(
      dir,
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted", ...flags],
      async (standin) => {
        const claim = await register(standin);
        const body = {
          grantId: await grant(standin, claim),
          issue: worldIssueKey(8),
          artifactId,
          version: 1,
        };
        const response = await post(standin, "/legion/v1/plans/register", body);
        expect(response.status).toBe(500);
        const { error } = LegionErrorResponse.parse(await response.json());
        expect(error).toContain("exited 1");
        expect(error).toContain(lastLine);
        expect(error).not.toContain("--- FAIL: TestRigPlanCheck");
        expect(lineOf(standin, "/legion/v1/plans/register")).toMatchObject({ status: 500, body });
      }
    );

    // A stand-in given no label and no Dispatch cannot ask the label, so it says so; and it cannot
    // read an issue it records nothing of (number 40), which the daemon answers as it answers a
    // daemon with no Dispatch (api/plan.go planOwner).
    const bare = freshDir();
    await withStandin(
      bare,
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted", ...plannedIssue(bare)],
      async (standin) => {
        const claim = await register(standin);
        const body = {
          grantId: await grant(standin, claim),
          issue: worldIssueKey(8),
          artifactId,
          version: 1,
        };
        const response = await post(standin, "/legion/v1/plans/register", body);
        expect(response.status).toBe(500);
        const { error } = LegionErrorResponse.parse(await response.json());
        expect(error).toContain("--label");
        expect(error).toContain("--dispatch");
        const unread = await post(standin, "/legion/v1/plans/register", {
          ...body,
          issue: worldIssueKey(40),
        });
        expect({
          status: unread.status,
          ...LegionErrorResponse.parse(await unread.json()),
        }).toEqual({
          status: 500,
          code: "DISPATCH_UNAVAILABLE",
          error: "Dispatch is unavailable",
        });
      }
    );
  } finally {
    dispatch.server.stop(true);
  }
});

/** A stand-in with a planted label and a stub Dispatch of one document on issue number 8 (or on
 *  the issue `dispatchOptions` names) at latest version 3, whose version 2 holds one plan task.
 *  `body` gets a call of register_plan for issue number 8 at one version of it, the stand-in, the
 *  requests Dispatch saw, the entry's directory and the document's id. */
async function withPlanCheck(
  dispatchOptions: {
    readonly issue?: string | null;
    readonly documentStatus?: number;
    readonly versionAnswer?: () => Record<string, unknown>;
    readonly versionHeaders?: Record<string, string>;
    readonly roles?: string;
  },
  body: (context: {
    readonly registerPlan: (version: number) => Promise<Response>;
    readonly standin: Standin;
    readonly seen: readonly SeenRequest[];
    readonly entryDir: string;
    readonly artifactId: string;
  }) => Promise<void>
): Promise<void> {
  const dir = freshDir();
  const { roles, ...stubOptions } = dispatchOptions;
  const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
  const artifactId = randomUUID();
  const markdown = ":::plan_task{#a}\nThe task.\n:::\n";
  const dispatch = stubDispatch({
    artifactId,
    issue: worldIssueKey(8),
    latest: 3,
    version: 2,
    markdown,
    blocks: [{ id: "a", type: "plan_task", from: 0, to: markdown.length - 1, attributes: [] }],
    ...stubOptions,
  });
  const tokenFile = path.join(dir, "dispatch-token");
  writeFileSync(tokenFile, `${fixtureSecret("dsp")}\n`, { mode: 0o600 });
  const flags = [
    ...plannedIssue(dir),
    "--label",
    label,
    ...(roles === undefined ? [] : ["--roles", roles]),
    "--dispatch",
    dispatch.url,
    tokenFile,
  ];
  try {
    await withStandin(
      dir,
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted", ...flags],
      async (standin) => {
        const claim = await register(standin);
        const registerPlan = async (version: number): Promise<Response> =>
          post(standin, "/legion/v1/plans/register", {
            grantId: await grant(standin, claim),
            issue: worldIssueKey(8),
            artifactId,
            version,
          });
        await body({ registerPlan, standin, seen: dispatch.seen, entryDir, artifactId });
      }
    );
  } finally {
    dispatch.server.stop(true);
  }
}

/** The statuses of the stand-in's log lines of register_plan, in order. */
function planStatuses(standin: Standin): number[] {
  return logLines(standin)
    .filter((line) => line.path === "/legion/v1/plans/register")
    .map((line) => line.status);
}

/** An answer the stub entry gives when it runs, so a row sees a check that should not have run. */
const RAN_ANYWAY = JSON.stringify({ status: 200, body: "{}" });

// Catches: a stand-in that answers a failed read of the run's Dispatch with a status of its own
// choosing, or that runs the label's check without the plan it could not read.
test("register_plan answers 502 when the run's Dispatch fails its read, and runs no entry", async () => {
  await withPlanCheck(
    { documentStatus: 503 },
    async ({ registerPlan, standin, entryDir, artifactId }) => {
      writeFileSync(path.join(entryDir, "planted-answer.json"), RAN_ANYWAY);
      const response = await registerPlan(2);
      expect(response.status).toBe(502);
      const refusal = LegionErrorResponse.parse(await response.json());
      expect(refusal.code).toBe("DISPATCH_FAILED");
      expect(refusal.error).toContain(`/api/v1/artifacts/${artifactId}`);
      expect(refusal.error).toContain("503");
      expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(false);
      expect(planStatuses(standin)).toEqual([502]);
    }
  );
});

// Catches: a register_plan that reads a document on no issue (Dispatch's `issue_key` null) as a
// failed read and answers 502 DISPATCH_FAILED, which tells the agent to try again, where the
// label's route answers 404 ARTIFACT_NOT_ON_ISSUE (architect.go).
test("register_plan refuses a document on no issue 404 ARTIFACT_NOT_ON_ISSUE, and runs no entry", async () => {
  await withPlanCheck({ issue: null }, async ({ registerPlan, standin, entryDir, artifactId }) => {
    writeFileSync(path.join(entryDir, "planted-answer.json"), RAN_ANYWAY);
    const response = await registerPlan(2);
    expect(response.status).toBe(404);
    expect(LegionErrorResponse.parse(await response.json())).toMatchObject({
      code: "ARTIFACT_NOT_ON_ISSUE",
      error: `${artifactId} is not a document of ${worldIssueKey(8)}`,
    });
    expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(false);
    expect(planStatuses(standin)).toEqual([404]);
  });
});

// Catches: a register_plan that takes another issue's document, a plan for an issue another tree's
// record holds, or one Dispatch does not hold, each of which the label's route refuses before it
// reads a block (api/plan.go planOwner and planAt, api/architect.go notOwned and
// cachedIssueReader), in its own words: the agent would read a 200 where the daemon answers it a
// refusal.
test("register_plan refuses another issue's document 404 ARTIFACT_NOT_ON_ISSUE, an issue another tree's record holds 403 ISSUE_OUTSIDE_TREE and one Dispatch does not hold 404 ISSUE_NOT_FOUND, and runs no entry for any", async () => {
  const dir = freshDir();
  const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
  writeFileSync(path.join(entryDir, "planted-answer.json"), RAN_ANYWAY);
  const artifactId = randomUUID();
  const markdown = ":::plan_task{#a}\nThe task.\n:::\n";
  const dispatch = stubDispatch({
    artifactId,
    issue: worldIssueKey(9),
    latest: 1,
    version: 1,
    markdown,
    blocks: [{ id: "a", type: "plan_task", from: 0, to: markdown.length - 1, attributes: [] }],
  });
  const tokenFile = path.join(dir, "dispatch-token");
  writeFileSync(tokenFile, `${fixtureSecret("dsp")}\n`, { mode: 0o600 });
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      { key: worldIssueKey(8), tree: worldIssueKey(7), phase: "admitted", status: "backlog" },
      { key: worldIssueKey(9), tree: worldIssueKey(7), phase: "admitted", status: "backlog" },
      { key: worldIssueKey(30), tree: worldIssueKey(29), phase: "admitted", status: "backlog" },
    ])
  );
  const flags = ["--issues", issuesFile, "--label", label, "--dispatch", dispatch.url, tokenFile];
  try {
    await withStandin(
      dir,
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted", ...flags],
      async (standin) => {
        const claim = await register(standin);
        const registerPlan = async (issue: string): Promise<Response> =>
          post(standin, "/legion/v1/plans/register", {
            grantId: await grant(standin, claim),
            issue,
            artifactId,
            version: 1,
          });
        const foreign = await registerPlan(worldIssueKey(8));
        expect(foreign.status).toBe(404);
        expect(LegionErrorResponse.parse(await foreign.json())).toMatchObject({
          code: "ARTIFACT_NOT_ON_ISSUE",
          error: `${artifactId} is not a document of ${worldIssueKey(8)}`,
        });
        // An issue another tree's record holds, and one the stand-in records nothing of, which it
        // reads from Dispatch, whose stub holds no issue.
        const outside = await registerPlan(worldIssueKey(30));
        expect({
          status: outside.status,
          ...LegionErrorResponse.parse(await outside.json()),
        }).toEqual({
          status: 403,
          code: "ISSUE_OUTSIDE_TREE",
          error: "issue is outside the architect tree",
        });
        const missing = await registerPlan(worldIssueKey(40));
        expect({
          status: missing.status,
          ...LegionErrorResponse.parse(await missing.json()),
        }).toEqual({
          status: 404,
          code: "ISSUE_NOT_FOUND",
          error: `${worldIssueKey(40)} is not a Dispatch issue`,
        });
        expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(false);
        // The document's own issue, in the claim's tree, reaches the label's check.
        expect((await registerPlan(worldIssueKey(9))).status).toBe(200);
        expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(true);
        expect(planStatuses(standin)).toEqual([404, 403, 404, 200]);
      }
    );
  } finally {
    dispatch.server.stop(true);
  }
});

/** The tree root of the rows of an issue the stand-in records nothing of (number 20), and the
 *  owner's issue under it (number 21), the issue of the claim, an architect's. */
const ROOT = worldIssueKey(20);
const OWNER = worldIssueKey(21);
/** A root of another tree (number 30), an issue of the world's project under a root of another
 *  project (number 31), and that root. */
const OTHER_TREE = worldIssueKey(30);
const UNDER_OTHER_PROJECT = worldIssueKey(31);
const OTHER_PROJECT = "OTHER-5";
/** The keys the replay gives the run's filings: the case's planned key, then two spare keys. */
const PLANNED = worldIssueKey(22);
const SPARES = [worldIssueKey(24), worldIssueKey(25)] as const;
/** The label's check's answer once it ran. */
const TAKEN = { status: 200, body: '{"taken":true}' };
/** What the state and the record route answer of an issue the stand-in records nothing of. */
const UNRECORDED = { inState: false, record: 404, code: "RECORD_NOT_FOUND" };

/** The run of an owner case as the daemon's planOwner sees it (api/plan.go): the replay's Dispatch
 *  over captures of ROOT, OWNER, OTHER_TREE, UNDER_OTHER_PROJECT and OTHER_PROJECT, with the
 *  tests' parser, whose filings take PLANNED, then SPARES; and the owner's stand-in on it, the
 *  architect of OWNER in the tree of ROOT at planning, its `--issues` the record's issues, ROOT
 *  and OWNER, and PLANNED in no phase, which records nothing of it. `body` gets `file`, the run's
 *  filing of an issue under a parent, answering its key; `move`, the run's update of an issue's
 *  status; `registerPlan`, the owner's register_plan of version 1 of a plan the run uploads to an
 *  issue once; and `recorded`, what the state and the record route answer of a key. The label's
 *  check answers TAKEN where it runs. */
async function withFilings(
  body: (run: {
    readonly file: (parent: string) => Promise<string>;
    readonly move: (key: string, status: string) => Promise<void>;
    readonly registerPlan: (key: string) => Promise<Response>;
    readonly recorded: (
      key: string
    ) => Promise<{ inState: boolean; record: number; code: string | undefined }>;
    readonly entryDir: string;
  }) => Promise<void>
): Promise<void> {
  const dir = freshDir();
  const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
  writeFileSync(path.join(entryDir, "planted-answer.json"), JSON.stringify(TAKEN));
  const at = "2026-01-01T00:00:00Z";
  const captured = (key: string, parent: string | null) =>
    capturedAnswer(
      `/api/v1/issues/${key}`,
      dispatchIssue(key, parent, { created_at: at, status: "in_progress" })
    );
  const reads = [
    captured(ROOT, null),
    captured(OWNER, ROOT),
    captured(OTHER_TREE, null),
    captured(UNDER_OTHER_PROJECT, OTHER_PROJECT),
    captured(OTHER_PROJECT, null),
    blockSchemaRead(parser.embeddedSchema()),
  ];
  const writes = new ReplayWrites(reads, { at, filed: [PLANNED], spareKeys: [...SPARES] }, parser);
  const replayDir = path.join(dir, "replay");
  mkdirSync(replayDir);
  const faults: StandInFault[] = [];
  const replay = await dispatchReplayStandIn(replayDir, {
    issueReadCounts: true,
    reads,
    withheld: [],
    at,
    session: "ses-owner",
    writes,
    onFault: (fault) => faults.push(fault),
  });
  /** One write of the run's to the replay, its answer's JSON; any answer but a 2xx throws. */
  const send = async (method: string, route: string, payload: Record<string, unknown>) => {
    const answered = await fetch(new URL(route, replay.url), {
      method,
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ ...payload, actor: { kind: "session", id: "ses-owner" } }),
    });
    const text = await answered.text();
    if (!answered.ok)
      throw new Error(`the replay answered ${method} ${route} ${answered.status}: ${text}`);
    return JSON.parse(text) as unknown;
  };
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      { key: ROOT, tree: ROOT, phase: "implementing", status: "in_progress" },
      { key: OWNER, tree: ROOT, phase: "planning", status: "in_progress" },
      { key: PLANNED, tree: ROOT, phase: null, status: "backlog" },
    ])
  );
  const plans = new Map<string, string>();
  try {
    await withStandin(
      dir,
      [
        PROJECT,
        OWNER,
        "architect",
        ...REPO,
        "planning",
        "--tree",
        ROOT,
        "--issues",
        issuesFile,
        "--label",
        label,
        "--dispatch",
        replay.url.origin,
      ],
      async (standin) => {
        const claim = await register(standin);
        await body({
          entryDir,
          file: async (parent) =>
            z.object({ key: z.string() }).parse(
              await send("POST", "/api/v1/issues", {
                project: WORLD_PROJECT.key,
                title: `A child of ${parent}`,
                parent,
              })
            ).key,
          move: async (key, status) => {
            await send("PATCH", `/api/v1/issues/${key}`, { status });
          },
          registerPlan: async (key) => {
            const artifactId =
              plans.get(key) ??
              z.object({ artifact: z.object({ id: z.string() }) }).parse(
                await send("POST", `/api/v1/issues/${key}/artifacts`, {
                  name: "plan.md",
                  content: '# Plan\n\n:::plan_task{#build steps="implementer"}\nBuild it.\n:::\n',
                })
              ).artifact.id;
            plans.set(key, artifactId);
            return post(standin, "/legion/v1/plans/register", {
              grantId: await grant(standin, claim),
              issue: key,
              artifactId,
              version: 1,
            });
          },
          recorded: async (key) => {
            const state = LegionStateResponse.parse(
              await (await fetch(`${standin.url}/legion/v1/state`)).json()
            );
            const record = await fetch(`${standin.url}/legion/v1/issues/${key}/record`);
            const { code } = z.object({ code: z.string().optional() }).parse(await record.json());
            return { inState: Object.hasOwn(state.issues, key), record: record.status, code };
          },
        });
      }
    );
  } finally {
    await replay.stop(true);
  }
  expect(faults).toEqual([]);
}

// Catches: a register_plan of an issue the stand-in records nothing of decided by the tree its
// --issues file gives it, or by its key's absence from that file, where the daemon's planOwner
// reads the issue from Dispatch and walks its parent chain to the claim's tree, ending before an
// issue of another project (api/architect.go treeChain): a planned key the run filed under a root
// of another tree would reach the label's check, as would the daemon's 403 ISSUE_OUTSIDE_TREE in
// other words than its own; or such an issue recorded in the state or the record route, which the
// daemon records nothing of.
test("register_plan refuses an issue the run filed outside the claim's tree 403 ISSUE_OUTSIDE_TREE, as the daemon reads it from Dispatch, and records it nowhere", async () => {
  await withFilings(async ({ file, registerPlan, recorded, entryDir }) => {
    const keys = [
      await file(OTHER_TREE),
      await file(OTHER_PROJECT),
      await file(UNDER_OTHER_PROJECT),
    ];
    expect(keys).toEqual([PLANNED, ...SPARES]);
    const [spare, deeper] = SPARES;
    const project = WORLD_PROJECT.key;
    const answers = [];
    for (const key of keys) {
      const response = await registerPlan(key);
      answers.push({
        status: response.status,
        ...LegionErrorResponse.parse(await response.json()),
      });
    }
    expect(answers).toEqual([
      {
        status: 403,
        code: "ISSUE_OUTSIDE_TREE",
        error: `${PLANNED} is outside the architect tree ${ROOT}`,
      },
      {
        status: 403,
        code: "ISSUE_OUTSIDE_TREE",
        error: `${spare} is outside the architect tree ${ROOT}: its parent ${OTHER_PROJECT} is of another project, so ${spare} is at the top of a tree of its own, which the daemon of its own project, ${project}, runs once ${spare} has the legion label and is todo`,
      },
      {
        status: 403,
        code: "ISSUE_OUTSIDE_TREE",
        error: `${deeper} is outside the architect tree ${ROOT}: it is under ${UNDER_OTHER_PROJECT}, whose parent ${OTHER_PROJECT} is of another project, so ${UNDER_OTHER_PROJECT} is at the top of a tree of its own, which the daemon of its own project, ${project}, runs once ${UNDER_OTHER_PROJECT} has the legion label and is todo`,
      },
    ]);
    expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(false);
    for (const key of keys)
      expect({ key, ...(await recorded(key)) }).toEqual({ key, ...UNRECORDED });
  });
});

// Catches: a register_plan that takes the plan of an issue the stand-in records nothing of only
// where its --issues file names it, where the daemon takes the plan of any issue whose Dispatch
// parent chain reaches the claim's tree (api/plan.go planOwner), through issues the run filed
// too: an issue the run filed under a spare key, which no list of the case names, refused 403; or
// a stand-in that records such an issue once its plan is taken, in its state or its record route,
// where the daemon gives the plan at generation 0 and records nothing. The control for the last:
// the stand-in's RECORDED keeping an issue in no phase.
test("register_plan takes the plan of an issue the run filed inside the claim's tree, under a planned key or a spare one, and records it nowhere", async () => {
  await withFilings(async ({ file, registerPlan, recorded, entryDir }) => {
    const planned = await file(OWNER);
    const spare = await file(planned);
    expect([planned, spare]).toEqual([PLANNED, SPARES[0]]);
    const seen = path.join(entryDir, "request-seen.json");
    for (const key of [planned, spare]) {
      rmSync(seen, { force: true });
      const response = await registerPlan(key);
      expect({ key, status: response.status, body: await response.text() }).toEqual({
        key,
        status: TAKEN.status,
        body: TAKEN.body,
      });
      expect(existsSync(seen)).toBe(true);
      expect({ key, ...(await recorded(key)) }).toEqual({ key, ...UNRECORDED });
    }
  });
});

// Catches: a register_plan that takes the plan of an issue the stand-in records nothing of
// whatever Dispatch's status of it, where the daemon takes it only while Dispatch shows it triage,
// backlog, icebox or todo, and refuses it otherwise 409 ISSUE_ALREADY_RELEASED in its own words
// (api/plan.go planOwner): a planned issue the run moved past todo would reach the label's check.
test("register_plan takes the plan of an issue it records nothing of while Dispatch shows it todo, and refuses it 409 ISSUE_ALREADY_RELEASED once the run moved it past todo", async () => {
  await withFilings(async ({ file, move, registerPlan, recorded, entryDir }) => {
    const planned = await file(OWNER);
    await move(planned, "todo");
    expect((await registerPlan(planned)).status).toBe(TAKEN.status);
    await move(planned, "in_progress");
    const seen = path.join(entryDir, "request-seen.json");
    rmSync(seen);
    const refused = await registerPlan(planned);
    expect({ status: refused.status, ...LegionErrorResponse.parse(await refused.json()) }).toEqual({
      status: 409,
      code: "ISSUE_ALREADY_RELEASED",
      error: `${planned} is in_progress in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo`,
    });
    expect(existsSync(seen)).toBe(false);
    expect(await recorded(planned)).toEqual(UNRECORDED);
  });
});

// Catches: a stand-in that cuts blocks out of a version it cannot read (no blocks, another
// version than the one asked for, a range past the markdown, a range that holds no fenced block),
// or runs the label's check on what it cut.
test("register_plan answers 502 for a version whose blocks it cannot read, and runs no entry", async () => {
  const markdown = ":::plan_task{#a}\nThe task.\n:::\n";
  const block = { id: "a", type: "plan_task", from: 0, to: markdown.length - 1, attributes: [] };
  const unreadable: readonly (readonly [string, Record<string, unknown>])[] = [
    ["no blocks", { markdown, number: 2 }],
    ["another version", { markdown, number: 3, blocks: [block] }],
    ["a range past the markdown", { markdown, number: 2, blocks: [{ ...block, to: 99 }] }],
    ["no fenced block", { markdown: "one line", number: 2, blocks: [{ ...block, to: 8 }] }],
  ];
  let answer: Record<string, unknown> = {};
  await withPlanCheck(
    { versionAnswer: () => answer },
    async ({ registerPlan, standin, entryDir }) => {
      writeFileSync(path.join(entryDir, "planted-answer.json"), RAN_ANYWAY);
      for (const [why, planted] of unreadable) {
        answer = planted;
        const response = await registerPlan(2);
        const refusal = LegionErrorResponse.parse(await response.json());
        expect({ why, status: response.status, code: refusal.code }).toEqual({
          why,
          status: 502,
          code: "PLAN_UNREADABLE",
        });
      }
      expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(false);
      expect(planStatuses(standin)).toEqual([502, 502, 502, 502]);
    }
  );
});

// Catches: a stand-in that reads a stored file's bytes as the version's plan, here a file saved as
// JSON that spells version 2 with its block under `Content-Disposition: attachment`, and runs the
// label's check on it, where the label's client refuses such an answer unread and its route answers
// 409 PLAN_VERSION_STORED_FILE (api/plan.go planAt).
test("register_plan refuses a version Dispatch serves as a stored file's bytes 409 PLAN_VERSION_STORED_FILE, and runs no entry", async () => {
  await withPlanCheck(
    {
      versionHeaders: {
        "Content-Disposition": `attachment; filename="plan-v2.md"; filename*=UTF-8''plan-v2.md`,
      },
    },
    async ({ registerPlan, standin, entryDir }) => {
      writeFileSync(path.join(entryDir, "planted-answer.json"), RAN_ANYWAY);
      const response = await registerPlan(2);
      expect(response.status).toBe(409);
      expect(LegionErrorResponse.parse(await response.json())).toMatchObject({
        code: "PLAN_VERSION_STORED_FILE",
      });
      expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(false);
      expect(planStatuses(standin)).toEqual([409]);
    }
  );
});

// Catches: a stand-in that asks Dispatch for the blocks of a version above the latest, or keeps
// that version from the label's check, whose own route refuses it before it reads any block.
test("register_plan gives the label's check a version above the latest with no blocks, and reads no version from Dispatch", async () => {
  await withPlanCheck({}, async ({ registerPlan, seen, entryDir, artifactId }) => {
    const planted = {
      status: 409,
      body: JSON.stringify({ code: "VERSION_NOT_IN_DISPATCH", error: `planted ${randomUUID()}` }),
    };
    writeFileSync(path.join(entryDir, "planted-answer.json"), JSON.stringify(planted));
    const response = await registerPlan(4);
    expect(response.status).toBe(409);
    expect(await response.text()).toBe(planted.body);
    expect(
      PlanRequest.parse(JSON.parse(readFileSync(path.join(entryDir, "request-seen.json"), "utf8")))
    ).toEqual({ artifactId, version: 4, latestVersion: 3, blocks: [] });
    expect(seen.map((request) => request.path)).toEqual([`/api/v1/artifacts/${artifactId}`]);
  });
});

// Catches: a stand-in that takes an entry's exit 0 for an answer when the entry left none.
test("register_plan answers 500 when the entry exits 0 and leaves no answer", async () => {
  await withPlanCheck({}, async ({ registerPlan, standin, entryDir }) => {
    writeFileSync(path.join(entryDir, "planted-no-answer"), "");
    const response = await registerPlan(2);
    expect(response.status).toBe(500);
    const refusal = LegionErrorResponse.parse(await response.json());
    expect(refusal.code).toBe("PLAN_CHECK_FAILED");
    expect(refusal.error).toContain("exited 0");
    expect(existsSync(path.join(entryDir, "request-seen.json"))).toBe(true);
    expect(planStatuses(standin)).toEqual([500]);
  });
});

// Catches: a stand-in that hands the tool a status no response carries (one below 200, or a body
// on a status that has none), which the server then fails in place of an answer.
test("register_plan answers 500 for a label answer whose status no response carries", async () => {
  await withPlanCheck({}, async ({ registerPlan, standin, entryDir }) => {
    for (const status of [101, 204]) {
      writeFileSync(
        path.join(entryDir, "planted-answer.json"),
        JSON.stringify({ status, body: "{}" })
      );
      const response = await registerPlan(2);
      const refusal = LegionErrorResponse.parse(await response.json());
      expect({ status, answered: response.status, code: refusal.code }).toEqual({
        status,
        answered: 500,
        code: "PLAN_CHECK_FAILED",
      });
      expect(refusal.error).toContain(`status ${status}`);
    }
    expect(planStatuses(standin)).toEqual([500, 500]);
  });
});

// Catches: a B3 owner's register_plan judged against builtin roles only, or a role-context
// refusal by an older label read as a plan refusal.
test("register_plan sends the case's deployment roles, and an unknown roles field is a check failure", async () => {
  const roles = path.join(freshDir(), "roles.json");
  const deployment: LaunchRole[] = [
    { name: "security-reviewer", type: "review", promptFile: "/run/roles/security-reviewer.md" },
  ];
  writeFileSync(roles, JSON.stringify(deployment));
  await withPlanCheck({ roles }, async ({ registerPlan, standin, entryDir }) => {
    writeFileSync(
      path.join(entryDir, "planted-answer.json"),
      JSON.stringify({ status: 200, body: '{"taken":true}' })
    );
    expect((await registerPlan(2)).status).toBe(200);
    expect(
      PlanRequest.parse(JSON.parse(readFileSync(path.join(entryDir, "request-seen.json"), "utf8")))
        .roles
    ).toEqual(deployment);
    rmSync(path.join(entryDir, "planted-answer.json"));
    writeFileSync(
      path.join(entryDir, "planted-failure.txt"),
      'rig_plan_test.go:36: the plan request: json: unknown field "roles"\nFAIL\n'
    );
    const refused = await registerPlan(2);
    expect(refused.status).toBe(500);
    expect(LegionErrorResponse.parse(await refused.json())).toMatchObject({
      code: "PLAN_CHECK_FAILED",
      error: expect.stringContaining('unknown field "roles"'),
    });
    expect(planStatuses(standin)).toEqual([200, 500]);
  });
  await withPlanCheck({}, async ({ registerPlan, entryDir }) => {
    writeFileSync(
      path.join(entryDir, "planted-answer.json"),
      JSON.stringify({ status: 200, body: '{"taken":true}' })
    );
    expect((await registerPlan(2)).status).toBe(200);
    expect(
      JSON.parse(readFileSync(path.join(entryDir, "request-seen.json"), "utf8"))
    ).not.toHaveProperty("roles");
  });
});
