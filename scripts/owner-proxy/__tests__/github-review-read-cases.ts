import { expect, spyOn } from "bun:test";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { recordGitHubFault, recordGitHubRead } from "./github-wire-fixture.ts";

type Fault = "failure" | "malformed" | "slow";
const repository = "example/managed";
const repoPath = `/repos/${repository}`;
const firstArrival = "2026-12-01T00:19:00Z";
const secondArrival = "2026-12-01T00:20:00Z";
const now = new Date("2026-12-01T00:25:00Z");
const url = (number: number) => `https://github.com/Example/Managed/pull/${number}`;
const team = { slug: "reviewers", organization: { login: "example" } };
const config = {
  owner: { github: "reviewer" },
  github: { orgs: ["example"], teams: ["example/reviewers"] },
} as ProxyConfig;
const scope = { config, projects: ["TEST"], mode: () => "shadow" as const };
const match = (number: number) => ({ number, pull_request: { html_url: url(number) } });
const pull = (number: number) => ({
  number,
  html_url: url(number),
  state: number < 30 ? "open" : "closed",
  head: { sha: "a".repeat(40) },
  requested_reviewers: [],
  requested_teams: [team],
});
const requested = (created_at: string) => ({
  event: "review_requested",
  requested_team: team,
  created_at,
});
const searchPath = "/search/issues";
const historyPath = `${repoPath}/issues/24/events`;
const pullPath = `${repoPath}/pulls/24`;

function trial(endpoint: string, fault: Fault) {
  let elapsed = 0;
  let phase = 0;
  const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
  const pages: number[] = [];
  const records: WakeEntry[] = [{ type: "start", id: "start", kind: "proxy", at: firstArrival }];
  const read: GitHubRead = recordGitHubRead(async (_configuration, _bound, path) => {
    const request = new URL(path, "https://api.github.com");
    const page = Number(request.searchParams.get("page") ?? 1);
    const direct = request.searchParams.get("q")?.includes("review-requested:reviewer");
    const affected = request.pathname === endpoint && (endpoint !== searchPath || direct);
    if (affected && fault === "failure") return new Response(null, { status: 503 });
    if (affected && fault === "malformed") recordGitHubFault(path, "malformed");
    const paged = affected && fault === "slow" && endpoint !== pullPath;
    if (paged) {
      pages.push(page);
      elapsed += 48_000;
      if (elapsed === 4 * 60_000) recordGitHubFault(path, "cutoff");
      request.searchParams.set("page", String(page + 1));
    }
    const headers = paged && page < 6 ? { link: `<${request.href}>; rel="next"` } : undefined;
    if (request.pathname === searchPath) {
      if (fault === "slow" && endpoint === pullPath && direct) elapsed = 4 * 60_000;
      const rows = !direct
        ? [match(23)]
        : paged
          ? [match(page === 6 ? 24 : 30 + page)]
          : [match(24)];
      const items = affected && fault === "malformed" ? [...rows, null] : rows;
      return Response.json(
        { total_count: paged ? 6 : items.length, incomplete_results: false, items },
        { headers }
      );
    }
    const number = Number(request.pathname.match(/\/(?:pulls|issues)\/(\d+)/)?.[1]);
    if (request.pathname.includes("/pulls/"))
      return Response.json(affected && fault === "malformed" ? null : pull(number));
    if (request.pathname.endsWith("/events")) {
      const events =
        paged && page < 6
          ? [{ event: "labeled" }]
          : [requested(number === 23 ? firstArrival : secondArrival)];
      return Response.json(affected && fault === "malformed" ? [null, ...events] : events, {
        headers,
      });
    }
    throw new Error(`Unexpected GitHub request ${path}`);
  });
  const source = createReviewSource({
    read,
    projects: async () => new Map([[repository, "TEST"]]),
    records: async () => [],
  });
  return {
    pages,
    cleanup: () => clock.mockRestore(),
    run(event = false) {
      elapsed = 0;
      const at = new Date(now.getTime() + phase++ * 60_000);
      return runWake({
        now: at,
        records: [...records],
        alwaysAsk: [],
        ...(event && {
          githubDelivery: {
            repository,
            number: 24,
            at: at.toISOString(),
            action: "review_requested",
          },
        }),
        sources: [
          {
            kind: "code_owner_reviews",
            mode: scope.mode,
            fullFromWaiting: source.fullFromWaiting,
            waiting: (saved) => source.readWaiting(scope, saved),
            full: (saved) => source.readFull(scope, saved),
            readGitHubEvent: (delivery, saved) => source.readGitHubEvent(scope, delivery, saved),
          },
        ],
        async append(fields) {
          const row = newEntry({
            ...JSON.parse(JSON.stringify(fields)),
            at: at.toISOString(),
            actor: "agent:review-fixture",
            session: "review-fixture",
          });
          records.push(row);
          return row;
        },
        async report() {
          return { ownerDelivered: true, errors: [], pending: [] };
        },
      });
    },
  };
}

export const reviewDiscoveryReadCases = [
  { name: "review search results", endpoint: searchPath },
  { name: "numbered review pull request", endpoint: pullPath },
  { name: "review request history", endpoint: historyPath },
].map(({ name, endpoint }) => ({
  name,
  async check(fault: Fault) {
    const periodic = trial(endpoint, fault);
    try {
      const first = await periodic.run();
      if (fault === "slow") {
        if (endpoint !== pullPath) expect(periodic.pages).toEqual([1, 2, 3, 4, 5]);
        const next = await periodic.run();
        expect(next.work).toContainEqual(
          expect.objectContaining({ item: url(24), arrived: secondArrival })
        );
        if (endpoint !== pullPath) expect(periodic.pages).toEqual([1, 2, 3, 4, 5, 6]);
      } else {
        expect(first.work).toContainEqual(expect.objectContaining({ item: url(23) }));
        expect(first.reports).toContainEqual(
          expect.objectContaining({ type: "source_unreadable" })
        );
        if (endpoint === historyPath) {
          expect(first.work).toContainEqual(
            expect.objectContaining({ item: url(24), arrived: null })
          );
        } else if (endpoint === searchPath && fault === "malformed") {
          expect(first.work).toContainEqual(
            expect.objectContaining({ item: url(24), arrived: secondArrival })
          );
        } else {
          expect(first.work.some(({ item }) => item === url(24))).toBe(false);
        }
      }
    } finally {
      periodic.cleanup();
    }
    if (endpoint === searchPath || (endpoint === pullPath && fault === "slow")) return;
    const event = trial(endpoint, fault);
    try {
      const first = await event.run(true);
      if (fault === "slow") {
        expect(event.pages).toEqual([1, 2, 3, 4, 5]);
        const next = await event.run();
        expect(next.work).toContainEqual(
          expect.objectContaining({ item: url(24), arrived: secondArrival })
        );
        expect(event.pages).toEqual([1, 2, 3, 4, 5, 6]);
        expect(
          next.reports.some(({ type, item }) => type === "missed_event" && item === url(24))
        ).toBe(false);
      } else {
        expect(first.reports).toContainEqual(
          expect.objectContaining({ type: "source_unreadable" })
        );
        if (endpoint === historyPath)
          expect(first.work).toContainEqual(
            expect.objectContaining({ item: url(24), arrived: null })
          );
        else expect(first.work).toEqual([]);
      }
    } finally {
      event.cleanup();
    }
  },
}));
