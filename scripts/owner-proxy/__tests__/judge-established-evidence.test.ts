import { expect, test } from "bun:test";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  manualCoverStoppedAt,
  readDispatchThread,
  readGitHubJudgementReviews,
} from "../../../skills/owner-proxy/scripts/lib/judge-established-evidence.ts";

const owner = "owner@example.test";
const ask = "11111111-1111-4111-8111-111111111111";
const item = `dispatch://BUILD-7/ask/${ask}`;
const arrived = "2026-05-15T11:00:00.000Z";
const cutoff = "2026-05-15T12:00:00.000Z";
const before = "2026-05-15T10:59:59.999999Z";
const reviewItem = "https://github.com/example/repo/pull/21";

test("a live ask reads direct owner replies since opening without exposing the sealed question", async () => {
  const got = await readDispatchThread(
    { id: ask, item, issue: "BUILD-7", arrived },
    owner,
    cutoff,
    async (path, at) => {
      expect([path, at]).toEqual([`/api/v2/asks/${ask}?include=thread`, cutoff]);
      const reply = {
        id: "22222222-2222-4222-8222-222222222222",
        ask_id: ask,
        created_at: "2026-05-15T11:30:00.000Z",
        author: { kind: "user", id: owner },
        body: "Keep the old queue for this change.",
      };
      return {
        id: ask,
        ref: item,
        issue_key: "BUILD-7",
        created_at: arrived,
        question: "Sealed question",
        options: [{ label: "Sealed label" }],
        thread: {
          replies: [
            reply,
            {
              ...reply,
              id: "33333333-3333-4333-8333-333333333333",
              body: "Agent action",
              author: { ...reply.author, act: { token_id: "proxy" } },
            },
            {
              ...reply,
              id: "44444444-4444-4444-8444-444444444444",
              body: "Earlier thread",
              created_at: before,
            },
          ],
        },
      };
    }
  );
  expect(got).toEqual([
    {
      link: `${item}/comment/22222222-2222-4222-8222-222222222222`,
      text: "Keep the old queue for this change.",
    },
  ]);
});

test("a historical case with a cutoff before opening has no visible own thread", async () => {
  expect(
    await readDispatchThread(
      { id: ask, item, issue: "BUILD-7", arrived },
      owner,
      before,
      async () => {
        throw new Error("The historical case must not request its unopened ask");
      }
    )
  ).toEqual([]);
});

test("GitHub evidence requires an act after the cover cutoff and excludes proxy receipts", async () => {
  const read = async (path: string) => {
    const review = (id: number, body: string, submitted_at = arrived) => ({
      id,
      user: { login: "owner" },
      state: "APPROVED",
      body,
      submitted_at,
      html_url: `${reviewItem}#pullrequestreview-${id}`,
    });
    if (path === "repos/example/repo/pulls/21/reviews?per_page=100&page=1") {
      return [
        review(1, "Owner reviewed."),
        review(2, "Proxy reviewed."),
        review(3, "Manual cover reviewed.", "2026-05-15T10:59:59.999998Z"),
        review(4, "Review at the boundary.", before),
      ];
    }
    const comment = (id: number, review: number, body: string) => ({
      id,
      user: { login: "owner" },
      pull_request_review_id: review,
      body,
      path: "src/lib.ts",
      created_at: arrived,
      updated_at: arrived,
      html_url: `${reviewItem}#discussion_r${id}`,
    });
    if (path === "repos/example/repo/pulls/21/comments?per_page=100&page=1") {
      return [
        comment(31, 1, "The owner requires the original staging order."),
        comment(32, 2, "A proxy comment."),
      ];
    }
    throw new Error(`Unexpected review read ${path}`);
  };
  const coverStoppedAt = "2026-05-15T10:59:59.999999Z";
  expect(
    await readGitHubJudgementReviews(reviewItem, "owner", cutoff, ["2"], read, coverStoppedAt)
  ).toEqual([
    { link: `${reviewItem}#pullrequestreview-1`, text: "APPROVED\nOwner reviewed." },
    {
      link: `${reviewItem}#discussion_r31`,
      text: "src/lib.ts\nThe owner requires the original staging order.",
    },
  ]);
  expect(await readGitHubJudgementReviews(reviewItem, "owner", cutoff, ["2"], read)).toEqual([]);
});

test("manual cover ends only for the named project or projects left out of retained_projects", () => {
  const entry = {
    type: "cover_cutoff",
    kind: "code_owner_reviews",
    actor: "manual_cover",
    session: "cover-fixture",
  };
  const scope = (project: string) => ({ kind: "code_owner_reviews", project });
  const projectCutoff = newEntry({ ...entry, project: "BUILD", at: before });
  const ownerCutoff = newEntry({ ...entry, retained_projects: ["OPS"], at: arrived });
  const questionCutoff = newEntry({ ...entry, kind: "questions", project: "OPS", at: before });
  expect(manualCoverStoppedAt(scope("BUILD"), [projectCutoff])).toBe(before);
  expect(manualCoverStoppedAt(scope("OPS"), [projectCutoff])).toBeUndefined();
  expect(manualCoverStoppedAt(scope("BUILD"), [ownerCutoff, projectCutoff])).toBe(before);
  expect(manualCoverStoppedAt(scope("TOOLS"), [ownerCutoff])).toBe(arrived);
  expect(manualCoverStoppedAt(scope("OPS"), [ownerCutoff, questionCutoff])).toBeUndefined();
});
