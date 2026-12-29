import { expect, test } from "bun:test";
import {
  prepareGitHubAct,
  verifyGitHubAct,
  verifyGitHubUndo,
} from "../../../skills/owner-proxy/scripts/kinds/github/acts.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ActContext, ActWrite } from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const repository = "example/managed";
const item = "https://github.com/example/managed/pull/23";
const path = "/repos/example/managed/pulls/23";
const head = "a".repeat(40);
const moved = "b".repeat(40);
const arrived = "2026-01-04T10:05:00Z";
const submitted = "2026-01-04T10:07:00Z";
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
  head: { sha: head },
  base: { sha: moved },
  title: "Add tests",
  body: "Review requested.",
  requested_reviewers: [],
  requested_teams: [{ slug: "storage", url: "https://api.github.com/orgs/example/teams/storage" }],
};
const own = {
  id: 745,
  user: { login: "Example-Owner" },
  body: text,
  state: "APPROVED",
  commit_id: head,
  submitted_at: submitted,
  html_url: `${item}#pullrequestreview-745`,
};

function fixture() {
  let reviews: (typeof own)[] = [];
  let current = pull;
  const reads: string[] = [];
  const writes: ActWrite[] = [];
  const read: GitHubRead = async (_config, repo, route) => {
    expect(repo).toBe(repository);
    reads.push(route);
    if (route === path) return Response.json(current);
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
      current = { ...pull, head: { sha: moved } };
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
      },
    },
    undo: {
      path: `${path}/reviews/745/dismissals`,
      method: "PUT",
      body: {
        event: "DISMISS",
        message: `The owner's proxy withdrew its stale review of ${head}.`,
      },
    },
  });
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a dismissal request");
  expect((await verifyGitHubUndo(ctx, checked.undo, source.read)).confirmed).toBe(false);
  expect(source.send(checked.undo).ok).toBe(true);
  expect((await verifyGitHubUndo(ctx, checked.undo, source.read)).confirmed).toBe(true);
  expect(source.reads.at(-1)).toBe(`${path}/reviews/745`);
  expect(source.reviews().map(({ id, state }) => ({ id, state }))).toEqual([
    { id: 746, state: "APPROVED" },
    { id: 745, state: "DISMISSED" },
  ]);
  expect(source.writes).toEqual([prepared.write, checked.undo]);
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
  source.setPull({ ...pull, head: { sha: moved } });
  source.setReviews(own);
  const checked = await source.verify();
  if (checked.status !== "stale" || !checked.undo) throw new Error("Expected a dismissal request");
  source.setReviews({ ...own, state: "DISMISSED", body: "Different review." });
  expect((await verifyGitHubUndo(ctx, checked.undo, source.read)).confirmed).toBe(false);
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
  source.setPull({ ...pull, head: { sha: moved } });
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
