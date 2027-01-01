import { afterEach, beforeEach, expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  type RepairContext,
  type ReviewRepairDelivery,
  replacementOf,
} from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-contract.ts";
import { dispatchRepair } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-dispatch.ts";
import { githubRepair } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-github.ts";

const acted = "2026-12-10T11:04:59.142043Z";
const corrected = "2026-12-11T03:05:00.512Z";
const repaired = "2026-12-11T03:06:00.581991Z";
const originalActor = { kind: "user", id: "owner@example.com", act: { session: "judging" } };
const dispatchOrigin = "https://dispatch.example";
const priorDispatchOrigin = process.env.DISPATCH_PUBLIC_URL;
const eventPage = "/api/v1/issues/FIX-10/events?order=desc&limit=200";

beforeEach(() => {
  process.env.DISPATCH_PUBLIC_URL = dispatchOrigin;
});

afterEach(() => {
  if (priorDispatchOrigin === undefined) delete process.env.DISPATCH_PUBLIC_URL;
  else process.env.DISPATCH_PUBLIC_URL = priorDispatchOrigin;
});

type FixtureAnswer = {
  at: string;
  user: string;
  selected: string[];
  text: string | null;
  act: { session: string; token_id: string };
};

function confirmedAnswerEvent(
  id: number,
  ask: string,
  kind: "question" | "approval",
  previous_answer: FixtureAnswer,
  answer: FixtureAnswer
) {
  return {
    id,
    seq: 11,
    issue_key: "FIX-10",
    artifact_id: null,
    project: "FIX",
    type: "ask.answered",
    actor: { ...originalActor, proven: true, act: answer.act },
    created_at: answer.at,
    notify: true,
    payload: { id: ask, kind, state: "answered", previous_answer, answer },
  };
}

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
  {
    comment: "Do not choose red. Example to avoid:\n```text\nSelect: red\n```",
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Do not choose red. Example to avoid:\n   ```text\nSelect: red\n   ```",
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Do not choose red. Example to avoid:\n\n    Select: red",
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Do not choose red. Example to avoid: `First sentence. Choose red. Last sentence`",
    selected: ["red"],
    expected: null,
  },
  { comment: "I would choose `green`.", selected: ["green"], expected: ["green"] },
  {
    comment:
      "A quoted example with a control character: `a\u0000b`.\n\nThe context changed. I would choose green.",
    selected: ["green"],
    expected: ["green"],
  },
  {
    comment: 'Do not choose red. Example to avoid: "First sentence. Choose red. Last sentence"',
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Do not choose red. Example to avoid: “First sentence. Choose red. Last sentence”",
    selected: ["red"],
    expected: null,
  },
  {
    comment: 'Do not choose red. Example to avoid: "First sentence.\nSelect: red\nLast sentence"',
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Do not choose red. Example to avoid: 'First sentence. Choose red. Last sentence'",
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Do not choose red. Example to avoid: ‘First sentence.\nSelect: red\nLast sentence’",
    selected: ["red"],
    expected: null,
  },
  {
    comment: 'Do not choose red. Example to avoid: “First sentence. Choose red. Last sentence"',
    selected: ["red"],
    expected: null,
  },
  {
    comment: 'The 5" cable note is wrong. Example to avoid: "First. Choose red. Last"',
    selected: ["red"],
    expected: null,
  },
  {
    comment: 'Do not choose red. Example to avoid: "A 5" cable. Choose red. Last"',
    selected: ["red"],
    expected: null,
  },
  {
    comment: 'The 5" cable note is wrong.\n\nSelect: green\n\nSee the "Cables" document.',
    selected: ["red"],
    expected: ["green"],
  },
  { comment: "I'd choose 'green'.", selected: ["green"], expected: ["green"] },
  { comment: 'I would choose "green".', selected: ["green"], expected: ["green"] },
  { comment: "Do not choose red.", selected: ["red"], expected: null },
  { comment: "Select: yellow", selected: ["red"], expected: null },
  {
    comment: "Do not choose red.\n~~~text\nChoose red.\n~~~",
    selected: ["red"],
    expected: null,
  },
  {
    comment: "Example to avoid:\n\n> Choose red.",
    selected: ["red"],
    expected: null,
  },
  { comment: "Do not choose red.\n\nSelect: `green`", selected: ["red"], expected: ["green"] },
  { comment: "Do not answer red.", selected: [], proposedText: "red", expected: null },
  {
    comment:
      "Do not answer red. Example to avoid: `First sentence. Answer with red. Last sentence`",
    selected: [],
    proposedText: "red",
    expected: null,
  },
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

test("a question repair reads back only with its saved token", async () => {
  const id = "55cd34d0-867b-43ad-96a3-dc04e8b82a63";
  const original = {
    id: "original-answer",
    at: acted,
    user: "owner@example.com",
    selected: ["blue"],
    text: null as string | null,
    act: { session: "judging", token_id: "original-token" },
  };
  let answer = original;
  const ctx = context(
    `dispatch://FIX-10/ask/${id}`,
    { answer: original },
    null,
    async ({ path }) => {
      if (path === eventPage) return [confirmedAnswerEvent(91, id, "question", original, answer)];
      if (path !== `/api/v1/asks/${id}`) throw new Error(`Unexpected path ${path}`);
      return {
        id,
        issue_key: "FIX-10",
        kind: "question",
        state: "answered",
        edited_at: null,
        author: { kind: "user", id: "asker@example.com" },
        options: [{ label: "blue" }, { label: "green" }],
        answer,
      };
    }
  );
  ctx.original.token_id = "original-token";
  ctx.correction.answer = "Select: green";
  const repair = await dispatchRepair(ctx, { kind: "question", selected: ["green"] });
  expect(repair.current).toBe(true);
  answer = {
    ...original,
    id: "replacement-answer",
    at: repaired,
    selected: ["green"],
    text: "The owner's proxy wrote this.\n\n<!-- owner-proxy-repair:fix -->",
    act: { session: "repair", token_id: "repair-token" },
  };
  expect((await repair.readBack("repair", "fix")).state).not.toBe("confirmed");
  expect((await repair.readBack("repair", "fix", "different-token")).state).not.toBe("confirmed");
  expect(await repair.readBack("repair", "fix", "repair-token")).toEqual({
    state: "confirmed",
    receipt: {
      id: "replacement-answer",
      link: `${dispatchOrigin}/api/v1/issues/FIX-10/events?ids=91`,
      at: repaired,
      decision: "green",
      source_event_id: 91,
    },
  });
});

test("approval action must follow the owner's affirmative choice", () => {
  const { correction } = context("dispatch://FIX-10", {}, null, async () => {
    throw new Error("The decision parser must not read a source");
  });
  correction.kind = "approvals";
  correction.answer = "Do not approve this. Request changes because the rollback step is missing.";
  const replacement = {
    kind: "approval",
    action: "approved",
    reason: "the rollback step is missing",
  };
  correction.owner_answer = { replacement };
  expect(replacementOf(correction)).toBeUndefined();
  correction.owner_answer = { replacement: { ...replacement, action: "changes_requested" } };
  expect(replacementOf(correction)).toMatchObject({ action: "changes_requested" });
  correction.answer = `${correction.answer}\n\nSelect: changes_requested`;
  correction.owner_answer = { replacement };
  expect(replacementOf(correction)).toMatchObject({ action: "changes_requested" });
  correction.answer = "The rollback step is missing.\n\n```\nSelect: approved\n```";
  expect(replacementOf(correction)).toBeUndefined();
  correction.answer =
    "Do not approve this because the rollback step is missing. Example: `First. Approve this. Last`";
  expect(replacementOf(correction)).toBeUndefined();
});

test("a closed approval repair binds the complete request and confirms every member", async () => {
  const id = "ae65ed3b-dfeb-4424-a68f-d021ba8eb994";
  const sibling = "9450ed76-2835-4b66-8010-3ab02c1357ba";
  const ask = "31aac5ba-7271-4dff-8402-b2523056eb44";
  const documents = [
    { artifact_id: id, version: 7 },
    { artifact_id: sibling, version: 3 },
  ];
  const originalAnswer = {
    at: acted,
    user: "owner@example.com",
    selected: ["Approve"],
    text: "Initial approval",
    act: { session: "judging", token_id: "original-token" },
  };
  const observedAsk = {
    id: ask,
    issue_key: "FIX-10",
    kind: "approval",
    state: "answered",
    edited_at: null as string | null,
    author: { kind: "user", id: "asker@example.com" },
    approval: { documents },
    answer: originalAnswer,
  };
  const mainReview = "ce921c8f-b620-4438-b641-4289e3d183c8";
  const otherReview = "4270b7f2-cbe6-4f84-9d5b-2fd751e33867";
  const priorReview = (artifact_id: string, version: number, reviewId: string) => ({
    artifact_id,
    version,
    id: reviewId,
    state: "approved",
    reason: "Initial approval",
    created_at: acted,
    actor: { ...originalActor, act: originalAnswer.act },
    ask_id: ask,
  });
  const priorMain = priorReview(id, 7, mainReview);
  const priorSibling = priorReview(sibling, 3, otherReview);
  const priorReviews = [priorMain, priorSibling];
  const sourceReviews = new Map(priorReviews.map((review) => [review.artifact_id, review]));
  let sourceAsk = observedAsk;
  let hasAnswerEvent = false;
  const ctx = context(
    `dispatch://FIX-10/ask/${ask}`,
    undefined,
    { documents },
    async ({ path }) => {
      if (path === `/api/v1/asks/${ask}`) return { ask: sourceAsk };
      if (path === eventPage)
        return hasAnswerEvent
          ? [confirmedAnswerEvent(92, ask, "approval", originalAnswer, sourceAsk.answer)]
          : [];
      for (const document of documents) {
        if (path === `/api/v1/artifacts/${document.artifact_id}/reviews`)
          return [sourceReviews.get(document.artifact_id)];
      }
      throw new Error(`Unexpected path ${path}`);
    }
  );
  ctx.original.judge_session = "judging";
  ctx.original.token_id = "original-token";
  ctx.original.read_back = { ask: observedAsk, answer: originalAnswer, reviews: priorReviews };
  const prepare = () =>
    dispatchRepair(ctx, {
      kind: "approval",
      action: "changes_requested",
      reason: "Add a rollback step.",
    });
  sourceReviews.set(sibling, { ...priorSibling, id: "competing-review" });
  expect((await prepare()).current).toBe(false);
  sourceReviews.set(sibling, priorSibling);
  sourceAsk = { ...observedAsk, edited_at: corrected };
  expect((await prepare()).current).toBe(false);
  sourceAsk = { ...observedAsk, answer: { ...originalAnswer, at: corrected } };
  expect((await prepare()).current).toBe(false);
  sourceAsk = observedAsk;
  const change = await prepare();
  expect(change.current).toBe(true);
  expect(change.operation.write?.("fix")).toMatchObject({
    authority: "owner",
    path: `/api/v2/asks/${ask}/approval-review-corrections`,
    body: {
      expected_edited_at: null,
      expected_answer_at: acted,
      documents: [
        { artifact_id: id, version: 7, expected_review_id: mainReview },
        { artifact_id: sibling, version: 3, expected_review_id: otherReview },
      ],
      state: "changes_requested",
      reason:
        "Add a rollback step.\n\n<!-- owner-proxy-repair:fix -->\n\nWritten by the owner's proxy, an agent that acts for the owner.",
      actor: { kind: "session", id: "repair" },
    },
  });
  const repairActor = { session: "repair", token_id: "new-token" };
  const reason =
    "Add a rollback step.\n\nThe owner's proxy wrote this.\n\n<!-- owner-proxy-repair:fix -->";
  sourceAsk = {
    ...observedAsk,
    answer: {
      at: repaired,
      user: "owner@example.com",
      selected: ["Request changes"],
      text: reason,
      act: repairActor,
    },
  };
  const replacementReview = {
    state: "changes_requested",
    reason,
    created_at: repaired,
    actor: { ...originalActor, act: repairActor },
  };
  sourceReviews.set(id, { ...priorMain, ...replacementReview, id: "new-main-review" });
  expect((await change.readBack("repair", "fix", "new-token")).state).not.toBe("confirmed");
  sourceReviews.set(sibling, {
    ...priorSibling,
    ...replacementReview,
    id: "new-sibling-review",
  });
  expect((await change.readBack("repair", "wrong-key", "new-token")).state).not.toBe("confirmed");
  expect((await change.readBack("repair", "fix", "different-token")).state).not.toBe("confirmed");
  expect((await change.readBack("repair", "fix", "new-token")).state).not.toBe("confirmed");
  hasAnswerEvent = true;
  expect(await change.readBack("repair", "fix", "new-token")).toEqual({
    state: "confirmed",
    receipt: {
      id: `${ask}:${repaired}`,
      at: repaired,
      link: `${dispatchOrigin}/api/v1/issues/FIX-10/events?ids=92`,
      decision: "Request changes, Add a rollback step.",
      source_event_id: 92,
    },
  });
});

test("repairs approval of a project document using its matched version and review", async () => {
  const id = "ae65ed3b-dfeb-4424-a68f-d021ba8eb994";
  const ask = "31aac5ba-7271-4dff-8402-b2523056eb44";
  const review = "ce921c8f-b620-4438-b641-4289e3d183c8";
  const root = `/api/v1/artifacts/${id}`;
  const documents = [{ artifact_id: id, version: 7 }];
  const previous = {
    at: acted,
    user: "owner@example.com",
    selected: ["Approve"],
    text: "Initial approval",
    act: { session: "judging", token_id: "original-token" },
  };
  const priorAsk = {
    id: ask,
    issue_key: null,
    artifact_id: id,
    kind: "approval",
    state: "answered",
    edited_at: null,
    author: { kind: "user", id: "asker@example.com" },
    approval: { documents },
    answer: previous,
  };
  const priorReview = {
    id: review,
    ask_id: ask,
    artifact_id: id,
    version: 7,
    state: "approved",
    reason: previous.text,
    created_at: acted,
    actor: { ...originalActor, act: previous.act },
  };
  const reason =
    "Add a rollback step.\n\nThe owner's proxy wrote this.\n\n<!-- owner-proxy-repair:fix -->";
  const answer = {
    ...previous,
    at: repaired,
    selected: ["Request changes"],
    text: reason,
    act: { session: "repair", token_id: "repair-token" },
  };
  let corrected = false;
  const ctx = context(
    `dispatch://FIX/artifact/${id}/ask/${ask}`,
    undefined,
    { documents },
    async ({ path }) => {
      if (path === `/api/v1/asks/${ask}`)
        return { ask: corrected ? { ...priorAsk, answer } : priorAsk };
      if (path === root) return { id, issue_key: null, project: "FIX", slug: "project-guide-md" };
      if (path === `${root}/reviews`)
        return [
          corrected
            ? {
                ...priorReview,
                id: "aada3d5a-3e5f-4765-90d7-b54eca51c9dd",
                state: "changes_requested",
                created_at: repaired,
                reason,
                actor: { ...originalActor, act: answer.act },
              }
            : priorReview,
        ];
      if (path === `${root}/events?order=desc&limit=200`)
        return [
          {
            ...confirmedAnswerEvent(94, ask, "approval", previous, answer),
            issue_key: null,
            artifact_id: id,
          },
        ];
      throw new Error(`Unexpected path ${path}`);
    }
  );
  ctx.original.judge_session = "judging";
  ctx.original.token_id = "original-token";
  ctx.original.read_back = { ask: priorAsk, answer: previous, reviews: [priorReview] };
  const change = await dispatchRepair(ctx, {
    kind: "approval",
    action: "changes_requested",
    reason: "Add a rollback step.",
  });
  expect(change.current).toBe(true);
  expect(change.operation.write?.("fix")).toMatchObject({
    authority: "owner",
    path: `/api/v2/asks/${ask}/approval-review-corrections`,
    body: {
      documents: [{ artifact_id: id, version: 7, expected_review_id: review }],
      expected_answer_at: acted,
      state: "changes_requested",
    },
  });
  corrected = true;
  expect(await change.readBack("repair", "fix", "repair-token")).toMatchObject({
    state: "confirmed",
    receipt: {
      link: `${dispatchOrigin}${root}/events?ids=94`,
      source_event_id: 94,
      decision: "Request changes, Add a rollback step.",
    },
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
  expect((await change.readBack("repair", "fix")).state).not.toBe("confirmed");
  const seededComment = rows[0];
  if (!seededComment) throw new Error("The fixture did not record the source comment");
  seededComment.user = { login: "automation[bot]" };
  expect(await change.readBack("repair", "fix")).toEqual({
    state: "confirmed",
    receipt: { id: "271", link, at: repaired },
  });
});

test("an owner dismissal has one final attribution line after its body and repair marker", async () => {
  const item = "https://github.com/example-org/example-repo/pull/43";
  const pull = "/repos/example-org/example-repo/pulls/43";
  const head = "111aaa".padEnd(40, "0");
  const review = {
    id: 145,
    state: "APPROVED",
    commit_id: head,
    submitted_at: acted,
    user: { login: "example-owner" },
  };
  const ctx = context(item, { review }, head, async ({ path }) => {
    if (path === pull)
      return {
        html_url: item,
        merged: false,
        state: "open",
        head: { sha: head },
        user: { login: "author" },
      };
    if (path === `${pull}/reviews/145`) return review;
    if (path === "/repos/example-org/example-repo/issues/43/timeline?per_page=100") return [];
    throw new Error(`Unexpected path ${path}`);
  });
  const attribution = "Written by the owner's proxy, an agent that acts for the owner.";
  const change = await githubRepair(ctx, {
    kind: "pull_request",
    follow_up: `Add a rollback step.\n${attribution}\nThe owner's proxy wrote this.\nEND  \n`,
  });
  expect(change.current).toBe(true);
  expect(change.operation.write?.("fix")).toMatchObject({
    authority: "owner",
    method: "PUT",
    path: `${pull}/reviews/145/dismissals`,
    body: {
      message:
        "Daily review correction dispatch://FIX/artifact/review-md/comment/repair-reason\n\n" +
        `Add a rollback step.\nEND\n\n<!-- owner-proxy-repair:fix -->\n\n${attribution}`,
    },
  });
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
