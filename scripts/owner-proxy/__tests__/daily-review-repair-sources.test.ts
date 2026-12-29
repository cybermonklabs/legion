import { expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type {
  RepairContext,
  ReviewRepairDelivery,
} from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-contract.ts";
import { dispatchRepair } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-dispatch.ts";
import { githubRepair } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-github.ts";

const acted = "2026-12-10T11:04:59.142043Z";
const corrected = "2026-12-11T03:05:00.512Z";
const repaired = "2026-12-11T03:06:00.581991Z";
const originalActor = { kind: "user", id: "owner@example.com", act: { session: "judging" } };

function context(
  item: string,
  receipt: unknown,
  revision: RepairContext["original"]["revision"],
  request: ReviewRepairDelivery["request"]
): RepairContext {
  const original = {
    type: "confirmed",
    kind: "test_source",
    item,
    project: "FIX",
    mode: "decide" as const,
    id: "01KAA000000000000000000001",
    at: acted,
    actor: "person:owner@example.com",
    session: "judging",
    receipt,
    revision,
  };
  return {
    config: {
      report_to: "dispatch://FIX-10",
      owner: { email: "owner@example.com", github: "example-owner" },
    } as ProxyConfig,
    original,
    correction: {
      ...original,
      type: "owner_answer",
      answered_at: corrected,
      link: "dispatch://FIX/artifact/review-md/comment/repair-reason",
    },
    delivery: {
      session: "repair",
      request,
      async readComments() {
        return [];
      },
    },
  };
}

test.each([
  { comment: "Do not choose red. I would choose green.", selected: ["red"], expected: null },
  { comment: "Do not choose red. I would choose green.", selected: ["green"], expected: ["green"] },
  { comment: "Choose red.\nSelect: green", selected: ["red"], expected: ["green"] },
  { comment: "If the checks pass, choose red.", selected: ["red"], expected: null },
  { comment: "Do not answer red.", selected: [], proposedText: "red", expected: null },
])(
  "a source write requires an affirmative option choice in $comment",
  async ({ comment, selected, expected, ...input }) => {
    const id = "55cd34d0-867b-43ad-96a3-dc04e8b82a63";
    const previous = {
      id: "confirmed-answer",
      user: "owner@example.com",
      at: acted,
      selected: ["blue"],
      act: { session: "judging" },
    };
    const ctx = context(
      `dispatch://FIX-10/ask/${id}`,
      { answer: previous },
      null,
      async ({ path }) => {
        expect(path).toBe(`/api/v1/asks/${id}`);
        return {
          id,
          issue_key: "FIX-10",
          kind: "question",
          state: "answered",
          edited_at: null,
          author: { kind: "user", id: "asker@example.com" },
          answer: previous,
          options: ["red", "green", "blue"].map((label) => ({ label })),
        };
      }
    );
    ctx.correction.answer = comment;
    const prepare = () =>
      dispatchRepair(ctx, {
        kind: "question",
        selected: [...selected],
        ...("proposedText" in input && { text: input.proposedText }),
      });
    if (expected === null) {
      await expect(prepare()).rejects.toThrow("ambiguous");
    } else {
      const operation = await prepare();
      expect(operation.operation.write?.("fix").body?.selected).toEqual(expected);
    }
  }
);

test("approval is sent back at the judged document version and confirmed from its reviews", async () => {
  const id = "ae65ed3b-dfeb-4424-a68f-d021ba8eb994";
  const ask = "31aac5ba-7271-4dff-8402-b2523056eb44";
  const base = `/api/v1/artifacts/${id}`;
  const documents = [{ artifact_id: id, version: 7 }];
  const original = {
    id: "ce921c8f-b620-4438-b641-4289e3d183c8",
    artifact_id: id,
    version: 7,
    state: "approved",
    created_at: acted,
    actor: originalActor,
    ask_id: ask,
  };
  let review: Record<string, unknown> = original;
  const ctx = context(
    `dispatch://FIX-10/ask/${ask}`,
    { review: original },
    { documents },
    async ({ path }) => {
      if (path === `/api/v1/asks/${ask}`)
        return {
          ask: {
            id: ask,
            issue_key: "FIX-10",
            kind: "approval",
            state: "answered",
            author: { kind: "user", id: "asker@example.com" },
            approval: { documents },
          },
        };
      if (path === base)
        return {
          id,
          issue_key: "FIX-10",
          approval: { state: review.state, latest_version: 7, at: review.created_at },
        };
      if (path === `${base}/reviews`) return [review];
      throw new Error(`Unexpected path ${path}`);
    }
  );
  const change = await dispatchRepair(ctx, {
    kind: "approval",
    action: "changes_requested",
    reason: "Add a rollback step.",
  });
  expect(change.current).toBe(true);
  expect(change.operation.write?.("fix")).toMatchObject({
    authority: "owner",
    path: `${base}/versions/7/reviews`,
    body: {
      state: "changes_requested",
      reason:
        "Add a rollback step.\n\nThe owner's proxy wrote this.\n\n<!-- owner-proxy-repair:fix -->",
    },
  });
  review = {
    ...original,
    id: "a6875b43-77b9-40c9-8749-0ded3daa09f5",
    ask_id: null,
    state: "changes_requested",
    reason:
      "Add a rollback step.\n\nThe owner's proxy wrote this.\n\n<!-- owner-proxy-repair:fix -->",
    created_at: repaired,
    actor: { ...originalActor, act: { session: "repair" } },
  };
  expect(await change.readBack("repair", "wrong-key")).toBeUndefined();
  expect(await change.readBack("repair", "fix")).toEqual({
    id: "a6875b43-77b9-40c9-8749-0ded3daa09f5",
    at: repaired,
    link: `dispatch://FIX-10/artifact/${id}@v7`,
  });
});

test("a merged pull request gets a named follow-up comment using the session identity", async () => {
  const item = "https://github.com/example-org/example-repo/pull/43";
  const pull = "/repos/example-org/example-repo/pulls/43";
  const comments = "/repos/example-org/example-repo/issues/43/comments";
  const head = "111aaa".padEnd(40, "0");
  const review = {
    id: 145,
    state: "APPROVED",
    commit_id: head,
    submitted_at: acted,
    user: { login: "example-owner" },
  };
  const rows: Record<string, unknown>[] = [];
  const ctx = context(item, { review }, head, async ({ path }) => {
    if (path === pull)
      return {
        html_url: item,
        merged: true,
        head: { sha: head },
        user: { login: "example-author" },
      };
    if (path === `${pull}/reviews/145`) return review;
    if (path === `${comments}?per_page=100&sort=created&direction=desc`) return rows;
    throw new Error(`Unexpected path ${path}`);
  });
  const change = await githubRepair(ctx, {
    kind: "pull_request",
    follow_up: "Add a rollback step.",
  });
  const expectedBody =
    "Follow-up requested after the owner's correction on dispatch://FIX/artifact/review-md/comment/repair-reason\n\n" +
    "Add a rollback step.\n\n<!-- owner-proxy-repair:fix -->";
  expect(change.current).toBe(true);
  expect(change.operation.write?.("fix")).toMatchObject({
    authority: "session",
    path: comments,
    body: { body: expectedBody },
  });
  const link = `${item}#issuecomment-271`;
  rows.push({
    id: 271,
    html_url: link,
    body: expectedBody,
    created_at: repaired,
    user: { login: "example-owner" },
  });
  expect(await change.readBack("repair", "fix")).toBeUndefined();
  const seededComment = rows[0];
  if (!seededComment) throw new Error("The fixture did not record the source comment");
  seededComment.user = { login: "automation[bot]" };
  expect(await change.readBack("repair", "fix")).toEqual({ id: "271", link, at: repaired });
});

test("an approved and released deployment yields a notice naming the verified newer run", async () => {
  const repo = "example-org/example-repo";
  const path = `/repos/${repo}`;
  const item = `https://github.com/${repo}/actions/runs/513`;
  const newerRun = `https://github.com/${repo}/actions/runs/539`;
  let runNumber: number | undefined;
  const ctx = context(
    item,
    { deployment: { id: 561, environment: "scratch" } },
    { run_id: 513 },
    async (call) => {
      if (call.path === `${path}/actions/runs/513`)
        return { html_url: item, workflow_id: 11, run_number: 80 };
      if (call.path === `${path}/actions/runs/539`)
        return { html_url: newerRun, workflow_id: 11, run_number: runNumber };
      if (call.path === `${path}/actions/runs/513/approval_history`)
        return [
          {
            state: "approved",
            user: { login: "example-owner" },
            environments: [{ id: 34, name: "scratch" }],
          },
        ];
      if (call.path === `${path}/deployments/561/statuses`)
        return [
          {
            state: "success",
            environment: "scratch",
            log_url: `${item}/job/583`,
            created_at: acted,
          },
        ];
      throw new Error(`Unexpected path ${call.path}`);
    }
  );
  const replacement = { kind: "deployment" as const, newer_run: newerRun };
  expect((await githubRepair(ctx, replacement)).current).toBe(false);
  runNumber = 81;
  const change = await githubRepair(ctx, replacement);
  expect(change.current).toBe(true);
  expect(change.operation.write).toBeUndefined();
  expect(change.operation.notice).toMatchObject({
    newerRun,
    recipient: "person:owner@example.com",
  });
  expect(change.receipt("repair", "")).toEqual({ id: "561", at: acted, link: item });
});
