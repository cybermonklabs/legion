import { expect, test } from "bun:test";
import * as githubActs from "../../../skills/owner-proxy/scripts/kinds/github/acts.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ActContext, ActWrite } from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const { prepareGitHubAct, verifyGitHubAct, verifyGitHubUndo } = githubActs;

const repository = "example/managed";
const item = "https://github.com/example/managed/pull/23";
const path = "/repos/example/managed/pulls/23";
const head = "a".repeat(40);
const moved = "b".repeat(40);
const arrived = "2026-01-04T10:05:00Z";
const submitted = "2026-01-04T10:07:00Z";
const earlier = "2026-01-04T10:06:00Z";
const later = "2026-01-04T10:08:00Z";
const ref = "refs/heads/review";
const activityPath =
  "/repos/example/fork/activity?ref=refs%2Fheads%2Freview&direction=desc&per_page=2";
const text =
  "Approve the tests.\n\nThe owner's proxy wrote this.\n\nOwner proxy act intent (judge session).";
const github: ProxyConfig["github"] = {
  orgs: ["example"],
  teams: ["example/storage"],
  deploy_repositories: [],
};
const ctx: ActContext = {
  config: {
    owner: { email: "owner@example.com", github: "example-owner" },
    github,
  } as ProxyConfig,
  entry: {
    type: "intent",
    kind: "code_owner_reviews",
    id: "intent",
    at: submitted,
    actor: "session",
    session: "session",
    judge_session: "session",
    action: "approve",
    arrived,
    item,
    revision: head,
  },
  records: [],
  text,
};
const pull = {
  number: 23,
  html_url: item,
  state: "open",
  head: { sha: head, ref: "review", repo: { full_name: "example/fork" } },
  base: { sha: moved },
  title: "Add tests",
  body: "Review requested.",
  requested_reviewers: [],
  requested_teams: [{ slug: "storage", url: "https://api.github.com/orgs/example/teams/storage" }],
};
const own: {
  id: number;
  user: { login: string };
  body: string;
  state: string;
  commit_id: string;
  submitted_at?: string;
  html_url: string;
} = {
  id: 745,
  user: { login: "Example-Owner" },
  body: text,
  state: "APPROVED",
  commit_id: head,
  submitted_at: submitted,
  html_url: `${item}#pullrequestreview-745`,
};

function push(timestamp: string | undefined) {
  return {
    id: 654,
    before: head,
    after: moved,
    ref,
    timestamp,
    activity_type: "push",
    actor: { login: "contributor" },
  };
}

function fixture() {
  let reviews: (typeof own)[] = [];
  let current = pull;
  let activities: object[] = [];
  let pullAvailable = true;
  const reads: string[] = [];
  const writes: ActWrite[] = [];
  const read: GitHubRead = async (_config, repo, route) => {
    expect(repo).toBe(repository);
    reads.push(route);
    if (route === path)
      return pullAvailable ? Response.json(current) : new Response(null, { status: 502 });
    if (route === activityPath) return Response.json(activities);
    if (route === `${path}/reviews?per_page=100`) return Response.json(reviews);
    if (route === `${path}/reviews/745`) {
      const review = reviews.find(({ id }) => id === 745);
      return review ? Response.json(review) : new Response(null, { status: 404 });
    }
    throw new Error(`Unexpected GitHub read ${route}`);
  };
  function send(write: ActWrite) {
    writes.push(write);
    if (write.method === "POST") {
      expect(write.path).toBe(`${path}/reviews`);
      expect(write.body).toEqual({ event: "APPROVE", commit_id: head, body: text });
      reviews = [
        {
          ...own,
          id: 746,
          body: "Another action by the same owner.",
          html_url: `${item}#pullrequestreview-746`,
        },
        { ...own },
      ];
      return Response.json(own, { status: 201 });
    }
    expect(write.method).toBe("PUT");
    expect(write.path).toBe(`${path}/reviews/745/dismissals`);
    expect(write.body.event).toBe("DISMISS");
    reviews = reviews.map((review) =>
      review.id === 745 ? { ...review, state: "DISMISSED" } : review
    );
    return new Response(null, { status: 200 });
  }
  return {
    prepare: (input = ctx) => prepareGitHubAct(input, read),
    verify: () => verifyGitHubAct(ctx, read),
    read,
    send,
    reads,
    writes,
    reviews: () => reviews,
    move: (...events: object[]) => {
      current = { ...pull, head: { ...pull.head, sha: moved } };
      activities = events;
    },
    failPullRead: () => {
      pullAvailable = false;
    },
    setPull: (value: typeof pull) => {
      current = value;
    },
    setReviews: (...values: (typeof own)[]) => {
      reviews = values;
    },
  };
}

test("dismisses the exact review accepted after the head moves after the final read", async () => {
  const source = fixture();
  const prepared = await source.prepare();
  expect(prepared).toEqual({
    status: "ready",
    write: {
      path: `${path}/reviews`,
      method: "POST",
      body: { event: "APPROVE", commit_id: head, body: text },
    },
  });
  if (prepared.status !== "ready") throw new Error("Expected a review request");
  source.move(push(earlier));
  const response = source.send(prepared.write);
  expect(response.status).toBe(201);
  expect(source.reads.at(-1)).toBe(path);
  const checked = await source.verify();
  expect(checked).toMatchObject({
    status: "stale",
    receipt: {
      source_id: "745",
      acted_at: submitted,
      link: own.html_url,
      read_back: {
        pull: { head: moved, title: "Add tests", body: "Review requested." },
        review: own,
        head_change: { ordering: "before", activity: push(earlier) },
        needs_review: true,
      },
    },
    undo: {
      path: `${path}/reviews/745/dismissals`,
      method: "PUT",
      body: {
        event: "DISMISS",
        message: expect.any(String),
      },
    },
  });
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a dismissal request");
  expect((await verifyGitHubUndo(ctx, checked.undo, source.read)).confirmed).toBe(false);
  const reversal = { ...ctx, entry: { ...ctx.entry, read_back: checked.receipt.read_back } };
  expect(await githubActs.refreshGitHubUndo(reversal, checked.undo, source.read)).toBe(true);
  expect(source.send(checked.undo).ok).toBe(true);
  expect((await verifyGitHubUndo(ctx, checked.undo, source.read)).confirmed).toBe(true);
  expect(source.reads.at(-1)).toBe(`${path}/reviews/745`);
  expect(source.reviews().map(({ id, state }) => ({ id, state }))).toEqual([
    { id: 746, state: "APPROVED" },
    { id: 745, state: "DISMISSED" },
  ]);
  expect(source.writes).toEqual([prepared.write, checked.undo]);
});

test.each([
  { name: "a later push", evidence: [push(later)], ordering: "after" },
  { name: "a same-second push", evidence: [push(submitted)], ordering: "unknown" },
  { name: "an absent timestamp", evidence: [push(undefined)], ordering: "unknown" },
  { name: "an absent push", evidence: [], ordering: "unknown" },
  {
    name: "an unrelated ref",
    evidence: [{ ...push(earlier), ref: "refs/heads/unrelated" }],
    ordering: "unknown",
  },
  {
    name: "multiple changes at the same time",
    evidence: [push(earlier), { ...push(earlier), id: 653, before: moved, after: head }],
    ordering: "unknown",
  },
])("keeps the original review when read-back finds $name", async ({ evidence, ordering }) => {
  const source = fixture();
  const prepared = await source.prepare();
  if (prepared.status !== "ready") throw new Error("Expected a review request");
  expect(source.send(prepared.write).ok).toBe(true);
  source.move(...evidence);

  const checked = await source.verify();
  expect(checked).toMatchObject({
    status: "confirmed",
    reason: expect.any(String),
    receipt: {
      source_id: "745",
      acted_at: submitted,
      link: own.html_url,
      read_back: { pull: { head: moved }, needs_review: true, head_change: { ordering } },
    },
  });
  expect(checked).not.toHaveProperty("undo");
  expect(source.writes).toEqual([prepared.write]);
});

test("keeps the exact review when GitHub cannot read the current pull request", async () => {
  const source = fixture();
  source.setReviews(own);
  source.failPullRead();
  expect(await source.verify()).toMatchObject({
    status: "confirmed",
    reason: expect.any(String),
    receipt: { source_id: "745", read_back: { review: own, head_change: { ordering: "unknown" } } },
  });
});

test("keeps the exact review when GitHub omits the submission timestamp", async () => {
  const source = fixture();
  source.setReviews({ ...own, submitted_at: undefined });
  source.move(push(earlier));
  const checked = await source.verify();
  expect(checked).toMatchObject({
    status: "confirmed",
    receipt: { source_id: "745", read_back: { head_change: { ordering: "unknown" } } },
  });
  expect(checked).not.toHaveProperty("undo");
});

test("refresh refuses a prepared review when the head moves before the send", async () => {
  const source = fixture();
  const prepared = await source.prepare();
  if (prepared.status !== "ready") throw new Error("Expected a review request");
  source.move(push(earlier));
  expect(await githubActs.refreshGitHubAct(ctx, prepared.write, source.read)).toMatchObject({
    status: "changed",
  });
  expect(source.writes).toEqual([]);
});

test("does not dismiss when independent review history gives two matching native reviews", async () => {
  const source = fixture();
  const prepared = await source.prepare();
  if (prepared.status !== "ready") throw new Error("Expected a review request");
  expect(source.send(prepared.write).status).toBe(201);
  source.setReviews(own, { ...own, id: 746, html_url: `${item}#pullrequestreview-746` });
  expect(await source.verify()).toMatchObject({ status: "unknown" });
  expect(source.writes).toEqual([prepared.write]);
});

test("does not confirm a dismissal with the same review number and a foreign act body", async () => {
  const source = fixture();
  source.move(push(earlier));
  source.setReviews(own);
  const checked = await source.verify();
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a dismissal request");
  source.setReviews({ ...own, state: "DISMISSED", body: "Different review." });
  expect((await verifyGitHubUndo(ctx, checked.undo, source.read)).confirmed).toBe(false);
  const reversal = { ...ctx, entry: { ...ctx.entry, read_back: checked.receipt.read_back } };
  expect(await githubActs.refreshGitHubUndo(reversal, checked.undo, source.read)).toBe(false);
});

test("refresh refuses dismissal if the head returned to the same SHA after the review", async () => {
  const source = fixture();
  source.move(push(earlier));
  source.setReviews(own);
  const checked = await source.verify();
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a dismissal request");
  const reversal = { ...ctx, entry: { ...ctx.entry, read_back: checked.receipt.read_back } };
  expect(await githubActs.refreshGitHubUndo(reversal, checked.undo, source.read)).toBe(true);
  source.move(
    { ...push(later), id: 655 },
    { ...push(submitted), id: 654, before: moved, after: head }
  );
  expect(await githubActs.refreshGitHubUndo(reversal, checked.undo, source.read)).toBe(false);
  expect(source.writes).toEqual([]);
});

test("does not confirm another writer under the same login", async () => {
  const source = fixture();
  source.setReviews({ ...own, body: text.replace("(judge session)", "(judge other)") });
  expect(await source.verify()).toMatchObject({ status: "unknown" });
  expect(await source.prepare()).toMatchObject({ status: "answered" });
});

test("requires the expected owner, full text and judged commit for confirmation", async () => {
  const source = fixture();
  source.setReviews(
    { ...own, user: { login: "someone-else" } },
    { ...own, commit_id: moved },
    { ...own, body: `Different decision.\n\n${text}` }
  );
  expect(await source.verify()).toMatchObject({ status: "unknown" });
  source.setReviews(own);
  expect(await source.verify()).toMatchObject({
    status: "confirmed",
    receipt: { link: own.html_url },
  });
});

test("does not send for a closed, moved, or no-longer-requested pull request", async () => {
  const source = fixture();
  source.setPull({ ...pull, state: "closed" });
  expect(await source.prepare()).toMatchObject({ status: "answered" });
  source.move(push(earlier));
  expect(await source.prepare()).toMatchObject({ status: "changed" });
  source.setPull({ ...pull, requested_teams: [] });
  expect(await source.prepare()).toMatchObject({ status: "answered" });
});

test("binds a request for changes to the same head", async () => {
  const source = fixture();
  expect(
    await source.prepare({ ...ctx, entry: { ...ctx.entry, action: "request_changes" } })
  ).toMatchObject({
    status: "ready",
    write: { body: { event: "REQUEST_CHANGES", commit_id: head } },
  });
});
