import { expect, test } from "bun:test";
import type { DispatchGet } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { Mode } from "../../../skills/owner-proxy/scripts/lib/graph-config.ts";
import {
  type Coverage,
  CoverageUnreadable,
  type GhGet,
  reviewCoverage,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/coverage.ts";

const FIXED = "01930000-0000-7000-8000-000000000001";
const PR1 = { owner: "acme", repo: "app", number: 1 };

function askRow(
  id: string,
  question: string,
  where: {
    issue?: string;
    document?: { project: string; slug: string };
    waiting_on_person?: string;
    created_at?: string;
  }
): Record<string, unknown> {
  return {
    id,
    question,
    waiting_on_person: where.waiting_on_person ?? "ada@example.org",
    created_at: where.created_at ?? "2026-12-10T00:00:00Z",
    owner:
      where.issue !== undefined
        ? { issue: { key: where.issue } }
        : { document: { project: where.document?.project, slug: where.document?.slug } },
  };
}

interface Stubs {
  mode?: Mode;
  pull?: number | Record<string, unknown>;
  reviewers?: number | { users: { login: string }[]; teams: { slug: string }[] };
  asks?: Record<string, unknown[] | number>;
}

async function cover(pr: typeof PR1, stubs: Stubs): Promise<Coverage> {
  const gh: GhGet = async (path) => {
    if (path === `repos/${pr.owner}/${pr.repo}/pulls/${pr.number}`) {
      const pull = stubs.pull ?? { state: "open", merged: false };
      return typeof pull === "number" ? { status: pull, body: {} } : { status: 200, body: pull };
    }
    if (path === `repos/${pr.owner}/${pr.repo}/pulls/${pr.number}/requested_reviewers`) {
      const reviewers = stubs.reviewers ?? { users: [], teams: [] };
      return typeof reviewers === "number"
        ? { status: reviewers, body: {} }
        : { status: 200, body: reviewers };
    }
    return { status: 404, body: {} };
  };
  const get: DispatchGet = async (path) => {
    const match = /^\/api\/v1\/asks\/open\?project=([A-Z]+)$/.exec(path);
    if (match === null) return { status: 404, body: {} };
    const rows = stubs.asks?.[match[1] as string] ?? [];
    return typeof rows === "number"
      ? { status: rows, body: {} }
      : { status: 200, body: { asks: rows } };
  };
  return reviewCoverage(
    pr,
    {
      orgs: ["acme"],
      teams: ["acme/infra"],
      ownerGithub: "ada",
      ownerEmail: "ada@example.org",
      recordsProject: "REC",
      modeOf: async (owner, repo) =>
        owner === "acme" && repo === "app"
          ? { mode: stubs.mode ?? "shadow", project: "ACME" }
          : { mode: "off", project: null },
    },
    gh,
    get
  );
}

test("covered when the owner is a requested reviewer", async () =>
  expect(await cover(PR1, { reviewers: { users: [{ login: "Ada" }], teams: [] } })).toMatchObject({
    covered: true,
    mode: "shadow",
    reason: "review requested of ada",
    ask: null,
  }));

test("covered through a config team", async () =>
  expect(await cover(PR1, { reviewers: { users: [], teams: [{ slug: "infra" }] } })).toMatchObject({
    covered: true,
    reason: "review requested of acme/infra",
  }));

test("not covered when the kind is off for the repository's project", async () =>
  expect(await cover(PR1, { mode: "off" })).toMatchObject({ covered: false, mode: "off" }));

test("not covered for an issue number", async () =>
  expect(await cover(PR1, { pull: 404 })).toMatchObject({
    covered: false,
    reason: "not a pull request",
  }));

test("not covered for a merged pull request", async () =>
  expect(await cover(PR1, { pull: { state: "closed", merged: true } })).toMatchObject({
    covered: false,
  }));

test("not covered outside the config's organizations", async () =>
  expect(await cover({ owner: "other", repo: "app", number: 1 }, {})).toMatchObject({
    covered: false,
  }));

test("an open ask to the owner that names the pull request by URL covers it", async () => {
  const c = await cover(PR1, {
    asks: {
      ACME: [
        askRow(FIXED, "Review https://github.com/acme/app/pull/1 before Friday?", {
          issue: "ACME-5",
        }),
      ],
    },
  });
  expect(c.ask).toEqual({ id: FIXED, ref: `dispatch://ACME-5/ask/${FIXED}` });
});

test("an ask on a document that names it as owner/repo#n covers it, with the document's reference", async () => {
  const c = await cover(PR1, {
    asks: {
      ACME: [],
      REC: [
        askRow(FIXED, "Can acme/App#1 merge?", {
          document: { project: "REC", slug: "owner-proxy-record-2026-12-10-md" },
        }),
      ],
    },
  });
  expect(c.ask).toEqual({
    id: FIXED,
    ref: `dispatch://REC/artifact/owner-proxy-record-2026-12-10-md/ask/${FIXED}`,
  });
});

test("the same open ask is found again on the next judgement, so it is reused and never asked twice", async () => {
  const stubs: Stubs = {
    asks: {
      ACME: [
        askRow("01930000-0000-7000-8000-000000000002", "Review acme/app#1 again?", {
          issue: "ACME-5",
          created_at: "2026-12-11T00:00:00Z",
        }),
        askRow(FIXED, "Review acme/app#1?", { issue: "ACME-5" }),
      ],
    },
  };
  const [first, second] = [await cover(PR1, stubs), await cover(PR1, stubs)];
  expect(first.ask).toEqual({ id: FIXED, ref: `dispatch://ACME-5/ask/${FIXED}` });
  expect(second.ask).toEqual(first.ask);
});

test("an ask on another pull request does not cover it", async () => {
  const c = await cover(PR1, {
    asks: {
      ACME: [
        askRow("ask-3", "Review acme/app#12?", { issue: "ACME-5" }),
        askRow("ask-4", "See https://github.com/acme/app/pull/123", { issue: "ACME-5" }),
        askRow("ask-5", "Review acme/web#1?", { issue: "ACME-5" }),
        askRow("ask-6", "Review big-acme/app#1?", { issue: "ACME-5" }),
        askRow("ask-7", "Review mirror.acme/app#1?", { issue: "ACME-5" }),
      ],
    },
  });
  expect(c.ask).toBeNull();
});

test("asks made at the same time are ordered by id, whatever order they come in", async () => {
  const later = "01930000-0000-7000-8000-000000000003";
  const rows = (first: string, second: string) => ({
    asks: {
      ACME: [
        askRow(first, "Review acme/app#1?", { issue: "ACME-5" }),
        askRow(second, "Review acme/app#1?", { issue: "ACME-5" }),
      ],
    },
  });
  expect((await cover(PR1, rows(later, FIXED))).ask?.id).toBe(FIXED);
  expect((await cover(PR1, rows(FIXED, later))).ask?.id).toBe(FIXED);
});

test("an ask about the pull request that waits on another person does not cover it", async () =>
  expect(
    (
      await cover(PR1, {
        asks: {
          ACME: [
            askRow("ask-6", "Review acme/app#1?", {
              issue: "ACME-5",
              waiting_on_person: "grace@example.org",
            }),
          ],
        },
      })
    ).ask
  ).toBeNull());

test("a failed read is unreadable, never not covered", async () => {
  await expect(cover(PR1, { reviewers: 502 })).rejects.toThrow(CoverageUnreadable);
  await expect(cover(PR1, { asks: { ACME: 503 } })).rejects.toThrow(CoverageUnreadable);
});

test("a pull request or reviewers answer without its fields is unreadable, never not covered", async () => {
  await expect(cover(PR1, { pull: { merged: false } })).rejects.toThrow(
    "repos/acme/app/pulls/1 answered no state"
  );
  const noUsers = { teams: [] } as unknown as Stubs["reviewers"];
  await expect(cover(PR1, { reviewers: noUsers })).rejects.toThrow(
    "repos/acme/app/pulls/1/requested_reviewers answered no users list"
  );
});
