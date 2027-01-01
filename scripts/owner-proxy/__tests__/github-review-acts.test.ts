import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bindReviewDismissal } from "../../../skills/owner-proxy/scripts/kinds/github/act-review.ts";
import * as githubActs from "../../../skills/owner-proxy/scripts/kinds/github/acts.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import { actForEntry } from "../../../skills/owner-proxy/scripts/lib/act.ts";
import { runReleasedAct } from "../../../skills/owner-proxy/scripts/lib/act-send.ts";
import type {
  ActCheck,
  ActContext,
  ActWrite,
} from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const { prepareGitHubAct, verifyGitHubAct, verifyGitHubUndo } = githubActs;

import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

const repository = "example/managed";
const item = "https://github.com/example/managed/pull/23";
const path = "/repos/example/managed/pulls/23";
const reviewPath = `${path}/reviews/745`;
const timelinePath = "/repos/example/managed/issues/23/timeline";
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
    intent_id: "intent",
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

function sentContext(reviewId = own.id): ActContext {
  return {
    ...ctx,
    entry: {
      ...ctx.entry,
      type: "sent",
      state: "sent",
      token_id: tokenId,
      write_source_id: String(reviewId),
    },
  };
}

function sendingDismissal(checked: Extract<ActCheck, { status: "stale" }>) {
  if (!checked.undo) throw new Error("Expected a dismissal request");
  const entry = { ...sentContext().entry, ...checked.receipt };
  const write = bindReviewDismissal(checked.undo, entry, judge, tokenId);
  return {
    write,
    context: {
      ...ctx,
      entry: {
        ...entry,
        undo_state: "sending",
        undo_write: write,
        undo_judge_session: judge,
        undo_token_id: tokenId,
      },
    },
  };
}

function dismissalEvent(actor: string, write: ActWrite, at: string) {
  return {
    id: 810,
    event: "review_dismissed",
    created_at: at,
    actor: { login: actor, type: "User" },
    dismissed_review: {
      review_id: own.id,
      state: "approved",
      dismissal_message: write.body.message,
      dismissal_commit_id: null,
    },
  };
}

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
  const timeline: object[] = [];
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
    if (route.split("?")[0] === timelinePath) return Response.json(timeline);
    if (route === `${path}/reviews/745`) {
      const review = reviews.find(({ id }) => id === 745);
      return review ? Response.json(review) : new Response(null, { status: 404 });
    }
    throw new Error(`Unexpected GitHub read ${route}`);
  };
  function send(write: ActWrite, loseResponse = false) {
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
      if (loseResponse) throw new Error("Lost GitHub review response");
      return Response.json(own, { status: 201 });
    }
    expect(write.method).toBe("PUT");
    expect(write.path).toBe(`${path}/reviews/745/dismissals`);
    expect(write.body.event).toBe("DISMISS");
    timeline.push(dismissalEvent(own.user.login, write, later));
    reviews = reviews.map((review) =>
      review.id === 745 ? { ...review, state: "DISMISSED" } : review
    );
    return new Response(null, { status: 200 });
  }
  return {
    prepare: (input = ctx) => prepareGitHubAct(input, read),
    verify: (input = sentContext()) => verifyGitHubAct(input, read),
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
  const accepted: { id: number } = await response.json();
  const checked = await source.verify(sentContext(accepted.id));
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
        message: `The owner's proxy withdrew its stale review of ${head}.`,
      },
    },
  });
  if (checked.status !== "stale") throw new Error("Expected a stale review");
  const { context, write } = sendingDismissal(checked);
  expect(write.body.message).toBe(`${boundDismissalMessage("intent", own.id)}\n\n${disclosure}`);
  expect((await verifyGitHubUndo(context, write, source.read)).confirmed).toBe(false);
  expect(await githubActs.refreshGitHubUndo(context, write, source.read)).toBe(true);
  expect(source.send(write).ok).toBe(true);
  const beforeVerification = source.reads.length;
  expect((await verifyGitHubUndo(context, write, source.read)).confirmed).toBe(true);
  expect(source.reads.slice(beforeVerification)).toContain(reviewPath);
  expect(source.reads.slice(beforeVerification)).toContain(`${timelinePath}?per_page=100`);
  expect(source.reviews().map(({ id, state }) => ({ id, state }))).toEqual([
    { id: 746, state: "APPROVED" },
    { id: 745, state: "DISMISSED" },
  ]);
  expect(source.writes).toEqual([prepared.write, write]);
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

test("does not attribute a matching GitHub review with a different native ID", async () => {
  const source = fixture();
  const prepared = await source.prepare();
  if (prepared.status !== "ready") throw new Error("Expected a review request");
  source.move(push(earlier));
  const response = source.send(prepared.write);
  expect(response.status).toBe(201);
  const accepted: { id: number } = await response.json();
  expect(accepted.id).toBe(745);
  source.setReviews({ ...own, id: 746, html_url: `${item}#pullrequestreview-746` });

  const checked = await source.verify(sentContext(accepted.id));
  expect(checked).toMatchObject({ status: "unknown" });
  expect(checked).not.toHaveProperty("undo");
  expect(source.writes).toEqual([prepared.write]);
});

test("does not attribute a matching GitHub review after the POST response is lost", async () => {
  const source = fixture();
  const prepared = await source.prepare();
  if (prepared.status !== "ready") throw new Error("Expected a review request");
  source.move(push(earlier));
  expect(() => source.send(prepared.write, true)).toThrow("Lost GitHub review response");

  const checked = await source.verify({
    ...ctx,
    entry: { ...ctx.entry, type: "sending", state: "sending", token_id: tokenId },
  });
  expect(checked).toMatchObject({ status: "unknown" });
  expect(checked).not.toHaveProperty("undo");
  expect(source.writes).toEqual([prepared.write]);
});

test.each(["judge_session", "token_id"] as const)(
  "requires a nonblank saved %s even when the native review matches",
  async (field) => {
    const source = fixture();
    source.move(push(earlier));
    source.setReviews(own);
    const sent = sentContext();
    const checked = await source.verify({ ...sent, entry: { ...sent.entry, [field]: "  " } });
    expect(checked).toMatchObject({ status: "unknown" });
    expect(checked).not.toHaveProperty("undo");
  }
);

test.each(["message", "native review ID"] as const)(
  "refuses to send or credit a dismissal with a mismatched %s",
  async (mismatch) => {
    const source = fixture();
    source.move(push(earlier));
    source.setReviews(own);
    const checked = await source.verify();
    if (checked.status !== "stale") throw new Error("Expected a stale review");
    const { context, write } = sendingDismissal(checked);
    const message =
      mismatch === "message"
        ? `Different message.\n\n${write.body.message}`
        : boundDismissalMessage("intent", 746);
    const attempted = { ...write, body: { ...write.body, message } };
    const different = {
      ...context,
      entry: {
        ...context.entry,
        undo_write: attempted,
        ...(mismatch === "native review ID" && { write_source_id: "746" }),
      },
    };
    expect(await githubActs.refreshGitHubUndo(different, attempted, source.read)).toBe(false);
    expect(source.send(attempted).ok).toBe(true);
    expect((await verifyGitHubUndo(different, attempted, source.read)).confirmed).toBe(false);
  }
);

test("does not confirm a dismissal with the same review number and a foreign act body", async () => {
  const source = fixture();
  source.move(push(earlier));
  source.setReviews(own);
  const checked = await source.verify();
  if (checked.status !== "stale") throw new Error("Expected a stale review");
  const { context, write } = sendingDismissal(checked);
  source.setReviews({ ...own, body: "Different review." });
  expect(await githubActs.refreshGitHubUndo(context, write, source.read)).toBe(false);
  expect(source.send(write).ok).toBe(true);
  expect((await verifyGitHubUndo(context, write, source.read)).confirmed).toBe(false);
});

test("refresh refuses dismissal if the head returned to the same SHA after the review", async () => {
  const source = fixture();
  source.move(push(earlier));
  source.setReviews(own);
  const checked = await source.verify();
  if (checked.status !== "stale") throw new Error("Expected a stale review");
  const { context, write } = sendingDismissal(checked);
  expect(await githubActs.refreshGitHubUndo(context, write, source.read)).toBe(true);
  source.move(
    { ...push(later), id: 655 },
    { ...push(submitted), id: 654, before: moved, after: head }
  );
  expect(await githubActs.refreshGitHubUndo(context, write, source.read)).toBe(false);
  expect(source.writes).toEqual([]);
});

test("does not confirm another writer under the same login", async () => {
  const source = fixture();
  source.setReviews({ ...own, body: text.replace("(judge session)", "(judge other)") });
  expect(await source.verify()).toMatchObject({ status: "unknown" });
  expect(await source.prepare()).toMatchObject({ status: "answered" });
});

test("requires the expected owner, state, full text and judged commit for confirmation", async () => {
  const source = fixture();
  for (const review of [
    { ...own, user: { login: "someone-else" } },
    { ...own, commit_id: moved },
    { ...own, state: "CHANGES_REQUESTED" },
    { ...own, state: "DISMISSED" },
    { ...own, body: `Different decision.\n\n${text}` },
  ]) {
    source.setReviews(review);
    expect(await source.verify()).toMatchObject({ status: "unknown" });
  }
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

const releasedAct = new URL("../../../skills/owner-proxy/scripts/lib/act-send.ts", import.meta.url)
  .pathname;
const reviewKind = "code_owner_reviews";
const judge = "review-judge";
const recoveryJudge = "review-recovery";
const project = "DEMO";
const grant = { name: "FIXTURE_GITHUB_WRITE", id: "fixture-grant" };
const credential = "fixture-github-credential";
const tokenId = `sha256:${createHash("sha256").update(credential).digest("hex")}`;
const reviewText = "Approve the tests.";
const disclosure = "Written by the owner's proxy, an agent that acts for the owner.";
type ReviewPhase = "approval" | "dismissal" | "recovery";
type UndoIdentityField = "undo_judge_session" | "undo_token_id";

function boundDismissalMessage(intentId: string, reviewId: number) {
  const digest = createHash("sha256")
    .update(JSON.stringify([judge, tokenId, String(reviewId)]))
    .digest("hex");
  return `The owner's proxy withdrew its stale review of ${head}.\n\nOwner proxy dismissal ${intentId} (${digest}).`;
}

async function reviewCommandFixture(
  directory: string,
  phase: ReviewPhase,
  {
    omitReviewId = false,
    mismatchedUndoField,
  }: { omitReviewId?: boolean; mismatchedUndoField?: UndoIdentityField } = {}
) {
  const configPath = join(directory, "proxy.json");
  const ledgerPath = join(directory, "ledger.md");
  const ledger = openLedger(ledgerPath);
  const rows: ProxyEntry[] = [];
  const seed = {
    ...ledger,
    async append(entry: ProxyEntry) {
      rows.push(entry);
      return entry;
    },
  };
  const row = (fields: Record<string, unknown>) =>
    newEntry({ session: judge, actor: judge, ...fields });
  const append = (fields: Record<string, unknown>) => ledger.append(row(fields));
  await Bun.write(
    configPath,
    JSON.stringify({
      owner: ctx.config.owner,
      ledger: ledgerPath,
      report_to: `file:${join(directory, "reports.jsonl")}`,
      model: "fixture",
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: "decide",
        deployments: "off",
      },
      github,
      credentials: { github: { example: { read: "FIXTURE_GITHUB_READ", write: grant.name } } },
    })
  );
  const config = loadConfig(configPath);
  await appendDecideMeasurements(seed, config, reviewKind, judge);
  const start = await seed.append(
    row({
      type: "start",
      kind: "proxy",
      state: "active",
      at: new Date(Date.parse(config.changed_at) - 100).toISOString(),
    })
  );
  await seed.append(
    row({
      type: "grant_status",
      kind: "proxy",
      start_id: start.id,
      config_at: config.changed_at,
      read_grants: { FIXTURE_GITHUB_READ: "fixture-read-grant" },
      read_grant_expiries: { FIXTURE_GITHUB_READ: null },
      write_grants: { [grant.name]: grant.id },
      write_grant_expiries: { [grant.name]: null },
    })
  );
  rows.push(
    row({
      type: "sample_draw",
      kind: reviewKind,
      item,
      project,
      revision: head,
      arrived,
      mode: "decide",
      rate: 0,
      sampled: false,
    })
  );
  const { revision } = await readJudgeInstructions(config, project, rows);
  const intent = newEntry({
    type: "intent",
    state: "intent",
    at: new Date(Date.now() - 1).toISOString(),
    kind: reviewKind,
    session: judge,
    actor: judge,
    judge_session: judge,
    item,
    project,
    revision: head,
    arrived,
    mode: "decide",
    action: "approve",
    act_text: reviewText,
    instructions_revision: revision,
  });
  const boundIntent = { ...intent, intent_id: intent.id };
  rows.push(boundIntent);
  const review = {
    ...own,
    body: `${reviewText}\n\nThe owner's proxy wrote this.\n\nOwner proxy act ${intent.id} (judge ${judge}).`,
  };
  const current = phase === "approval" ? pull : { ...pull, head: { ...pull.head, sha: moved } };
  const dismissal: ActWrite = {
    path: `${reviewPath}/dismissals`,
    method: "PUT",
    body: { event: "DISMISS", message: `The owner's proxy withdrew its stale review of ${head}.` },
  };
  const boundDismissal = {
    ...dismissal,
    body: {
      ...dismissal.body,
      message: `${boundDismissalMessage(intent.id, review.id)}${phase === "recovery" ? "" : `\n\n${disclosure}`}`,
    },
  };
  const entry =
    phase === "approval"
      ? boundIntent
      : newEntry({
          ...boundIntent,
          id: undefined,
          at: undefined,
          type: "stale_caught",
          state: "undo_pending",
          undo_state: phase === "recovery" ? "sending" : "pending",
          undo_write: phase === "recovery" ? boundDismissal : dismissal,
          token_id: tokenId,
          undo_token_id:
            mismatchedUndoField === "undo_token_id" ? `sha256:${"a".repeat(64)}` : tokenId,
          undo_grant_id: grant.id,
          undo_judge_session:
            mismatchedUndoField === "undo_judge_session" ? "different-review-judge" : judge,
          write_source_id: String(review.id),
          source_id: String(review.id),
          source_id_kind: "native",
          link: review.html_url,
          acted_at: review.submitted_at,
          read_back: {
            review,
            pull: { item, head: moved, base: moved, state: "open" },
            head_change: { ordering: "before", activity: push(earlier) },
            needs_review: true,
          },
        });
  if (entry !== boundIntent) rows.push(entry);
  let markdown = "";
  for (const row of rows) {
    const day = (row.arrived ?? row.at).slice(0, 10);
    markdown = insertInDay(markdown, day, entrySection(row), renderEntry(row));
  }
  const preload = join(directory, "github-fetch.js");
  const dispatch = join(directory, "dispatch");
  const broker = join(directory, "agent-secrets");
  await Promise.all([
    Bun.write(ledgerPath, markdown),
    Bun.write(
      preload,
      `const send = globalThis.fetch;
globalThis.fetch = (input, init) => {
  const url = new URL(input);
  if (url.origin !== "https://api.github.com") throw new Error("Unexpected fixture origin");
  const target = new URL(process.env.OWNER_PROXY_TEST_GITHUB_ORIGIN);
  target.pathname = url.pathname;
  target.search = url.search;
  return send(target, init);
};\n`
    ),
    writeFile(
      dispatch,
      `#!/bin/sh
[ "$#" = 3 ] && [ "$1" = api ] && [ "$2" = --path ] && [ "$3" = /api/v1/projects ] || exit 4
printf '%s\\n' '${JSON.stringify([{ key: project, default_repo: repository }])}'\n`,
      { mode: 0o700 }
    ),
    writeFile(
      broker,
      `#!/bin/sh
[ "$1" = FIXTURE_GITHUB_READ=OWNER_PROXY_GITHUB_READ_TOKEN ] || exit 4
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$#" -ge 2 ] || exit 5
shift
bun="$1"
shift
exec env OWNER_PROXY_GITHUB_READ_TOKEN=${credential} "$bun" --preload "$OWNER_PROXY_TEST_GITHUB_PRELOAD" "$@"\n`,
      { mode: 0o700 }
    ),
  ]);

  let nativeReview = phase === "approval" ? undefined : review;
  const timeline: object[] = [];
  if (phase === "recovery") {
    nativeReview = { ...review, state: "DISMISSED" };
    const actor = mismatchedUndoField ? own.user.login : "other-maintainer";
    const observed = mismatchedUndoField
      ? boundDismissal
      : {
          ...dismissal,
          body: { event: "DISMISS", message: "The maintainer dismissed this review." },
        };
    timeline.push(dismissalEvent(actor, observed, new Date().toISOString()));
  }
  const refresh = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const reads: string[] = [];
  const writes: string[] = [];
  const dismissalBodies: unknown[] = [];
  const reviewBodies: unknown[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const route = url.pathname;
      if (request.method !== "GET") writes.push(`${request.method} ${route}`);
      if (request.headers.get("authorization") !== `Bearer ${credential}`)
        return new Response(null, { status: 401 });
      if (request.method === "POST" && route === `${path}/reviews`) {
        reviewBodies.push(await request.json());
        nativeReview = review;
        return Response.json(omitReviewId ? {} : review, { status: 201 });
      }
      if (request.method === "PUT" && route === dismissal.path) {
        const body = (await request.json()) as ActWrite["body"];
        dismissalBodies.push(body);
        nativeReview = { ...review, state: "DISMISSED" };
        timeline.push(
          dismissalEvent(own.user.login, { ...dismissal, body }, new Date().toISOString())
        );
        return new Response(null, { status: 200 });
      }
      if (request.method !== "GET") return new Response(null, { status: 404 });
      reads.push(route);
      if (route === "/user") return Response.json({ login: ctx.config.owner.github });
      if (
        request.headers.has("x-owner-proxy-judge-session") &&
        phase !== "recovery" &&
        route === (phase === "approval" ? path : reviewPath)
      ) {
        const sending = (await ledger.readDays()).findLast((row) => row.item === item);
        if (
          phase === "approval" ? sending?.type === "sending" : sending?.undo_state === "sending"
        ) {
          refresh.resolve();
          await release.promise;
        }
      }
      if (route === path) return Response.json(current);
      if (route === `${path}/reviews`) return Response.json(nativeReview ? [nativeReview] : []);
      if (route === reviewPath && nativeReview) return Response.json(nativeReview);
      if (route === timelinePath) return Response.json(timeline);
      if (route + url.search === activityPath) return Response.json([push(earlier)]);
      return new Response(null, { status: 404 });
    },
  });
  const args = [
    phase === "approval" ? "send" : "reverse",
    configPath,
    grant.name,
    grant.id,
    entry.id,
    judge,
    ...(phase === "dismissal" ? [JSON.stringify(dismissal)] : []),
  ];
  const env = {
    PATH: `${directory}:${process.env.PATH}`,
    XDG_STATE_HOME: directory,
    OMP_SESSION_ID: phase === "recovery" ? recoveryJudge : judge,
    OWNER_PROXY_TEST_GITHUB_ORIGIN: server.url.origin,
    OWNER_PROXY_TEST_GITHUB_PRELOAD: preload,
    DISPATCH_URL: server.url.origin,
    OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined,
  };
  const runInProcess = async () => {
    const previous = Object.keys(env).map((key) => [key, process.env[key]] as const);
    const fetch = globalThis.fetch;
    try {
      for (const [key, value] of Object.entries(env)) {
        if (value === undefined) delete process.env[key];
        else process.env[key] = value;
      }
      globalThis.fetch = Object.assign(
        (input: string | URL | Request, init?: RequestInit) => {
          const url = new URL(input instanceof Request ? input.url : input);
          if (url.origin !== "https://api.github.com") throw new Error("Unexpected fixture origin");
          return fetch(new URL(`${url.pathname}${url.search}`, server.url.origin), init);
        },
        { preconnect: fetch.preconnect }
      );
      const result =
        phase === "recovery"
          ? await actForEntry(entry.id, configPath, recoveryJudge, true)
          : await runReleasedAct("send", configPath, grant, entry.id, judge, credential);
      return { code: 0, stdout: JSON.stringify(result), stderr: "" };
    } finally {
      globalThis.fetch = fetch;
      for (const [key, value] of previous) {
        if (value === undefined) delete process.env[key];
        else process.env[key] = value;
      }
    }
  };
  const run = async () => {
    if (phase === "recovery" || omitReviewId) return runInProcess();
    const child = Bun.spawn([process.execPath, "--preload", preload, releasedAct, ...args], {
      stdout: "pipe",
      stderr: "pipe",
      env: { ...process.env, ...env, OWNER_PROXY_ACT_CREDENTIAL: credential },
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stdout, stderr };
  };
  return {
    append,
    ledger,
    reads,
    writes,
    refresh,
    release,
    server,
    run,
    dismissalBodies,
    reviewBodies,
    expectedReviewBody: `${reviewText}\n\nOwner proxy act ${intent.id} (judge ${judge}).\n\n${disclosure}`,
    boundDismissal,
  };
}

test.each([
  { phase: "approval", change: "none", expected: [`POST ${path}/reviews`] },
  { phase: "approval", change: "stop", expected: [] },
  { phase: "approval", change: "mode_hold", expected: [] },
  { phase: "dismissal", change: "none", expected: [`PUT ${reviewPath}/dismissals`] },
  { phase: "dismissal", change: "stop", expected: [] },
] as const)(
  "GitHub sends $phase after refresh only with current authority ($change)",
  async ({ phase, change, expected }) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-review-refresh-"));
    try {
      const command = await reviewCommandFixture(dir, phase);
      const result = command.run();
      try {
        await Promise.race([
          command.refresh.promise,
          result.then((outcome) => {
            throw new Error(`Act exited before its refresh: ${JSON.stringify(outcome)}`);
          }),
        ]);
        const sending = (await command.ledger.readDays()).findLast((row) => row.item === item);
        expect(sending).toMatchObject(
          phase === "approval" ? { type: "sending" } : { undo_state: "sending" }
        );
        if (phase === "dismissal") {
          expect(sending).toMatchObject({
            undo_write: command.boundDismissal,
            undo_judge_session: judge,
            undo_token_id: tokenId,
          });
        }
        expect(command.writes).toEqual([]);
        if (change === "stop") await command.append({ type: "stop", kind: "proxy" });
        if (change === "mode_hold") await command.append({ type: "mode_hold", kind: reviewKind });
        command.release.resolve();
        const outcome = await result;
        expect(command.writes, JSON.stringify(outcome)).toEqual([...expected]);
        expect(outcome.code, JSON.stringify(outcome)).not.toBe(137);
        if (change === "none") expect(outcome.code, JSON.stringify(outcome)).toBe(0);
        if (phase === "approval" && change === "none") {
          expect(command.reviewBodies).toEqual([
            { event: "APPROVE", commit_id: head, body: command.expectedReviewBody },
          ]);
          const rows = (await command.ledger.readDays()).filter((row) => row.item === item);
          expect(rows.find((row) => row.type === "sent")?.write_source_id).toBe("745");
          expect(rows.at(-1)).toMatchObject({ type: "confirmed", source_id: "745" });
        }
        if (phase === "dismissal" && change === "none")
          expect(command.dismissalBodies).toEqual([command.boundDismissal.body]);
      } finally {
        command.release.resolve();
        await result;
        command.server.stop(true);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
);

test("recovery does not credit a dismissal by another GitHub actor or retry the review", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-review-dismissal-"));
  try {
    const command = await reviewCommandFixture(dir, "recovery");
    try {
      const outcome = await command.run();
      expect(outcome.code, JSON.stringify(outcome)).toBe(0);
      expect(command.writes).toEqual([]);
      expect(command.reads).toContain(reviewPath);
      const rows = (await command.ledger.readDays()).filter((row) => row.item === item);
      expect(rows.at(-1)).toMatchObject({
        type: "stale_caught",
        state: "final",
        undo_state: "dismissed by other-maintainer",
      });
      expect(rows.filter((row) => row.undo_state === "reversed" || row.state === "retry")).toEqual(
        []
      );
      expect(command.reads).toContain(timelinePath);
    } finally {
      command.server.stop(true);
    }
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("GitHub review command records unknown after a successful POST without a review ID", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-review-no-id-"));
  try {
    const command = await reviewCommandFixture(dir, "approval", { omitReviewId: true });
    try {
      command.release.resolve();
      const outcome = await command.run();
      expect(outcome.code, JSON.stringify(outcome)).toBe(0);
      expect(command.writes, JSON.stringify(outcome)).toEqual([`POST ${path}/reviews`]);
      const rows = (await command.ledger.readDays()).filter((row) => row.item === item);
      expect(rows.at(-1)).toMatchObject({ type: "unknown" });
      expect(JSON.parse(outcome.stdout)).toMatchObject({ status: "unknown" });
      expect(rows.some((row) => row.undo_write || row.state === "retry")).toBe(false);
    } finally {
      command.server.stop(true);
    }
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test.each([{ field: "undo_judge_session" }, { field: "undo_token_id" }] as const)(
  "GitHub recovery refuses dismissal credit when $field disagrees with the observed message",
  async ({ field }) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-review-dismissal-identity-"));
    try {
      const command = await reviewCommandFixture(dir, "recovery", { mismatchedUndoField: field });
      try {
        const outcome = await command.run();
        expect(outcome.code, JSON.stringify(outcome)).toBe(0);
        expect(command.writes).toEqual([]);
        const rows = (await command.ledger.readDays()).filter((row) => row.item === item);
        expect(rows.at(-1)).toMatchObject({
          type: "stale_caught",
          state: "final",
          undo_state: "The reversal could not be confirmed",
        });
        expect(
          rows.filter((row) => row.undo_state === "reversed" || row.state === "retry")
        ).toEqual([]);
      } finally {
        command.server.stop(true);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
);
