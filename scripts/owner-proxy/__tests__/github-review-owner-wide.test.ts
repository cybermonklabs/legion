import { afterEach, expect, spyOn, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runWake, type WakeResult } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import {
  assertGitHubWireRequests,
  recordGitHubFault,
  recordGitHubRead,
} from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const kind = "code_owner_reviews";
const list = "/orgs/example/repos?type=all&per_page=100";
const listPageTwo = `${list}&page=2`;
const firstRepo = "example/unmapped";
const secondRepo = "example/another";
const firstItem = "https://github.com/example/unmapped/pull/23";
const secondItem = "https://github.com/example/another/pull/23";
const firstEvents = "/repos/example/unmapped/issues/23/events?per_page=100";
const revision = "a".repeat(40);
const requested = "2026-01-04T10:05:00Z";
const firstWake = "2026-01-04T10:10:00Z";
const secondWake = "2026-01-04T10:15:00Z";
const projects = new Map(
  Array.from({ length: 6 }, (_, n) => [`example/excluded-${n}`, `OFF${n}`] as const)
);
const exclusions = [...projects.values()];

const search = (repository: string) =>
  `/search/issues?${new URLSearchParams({
    q: `is:pr is:open repo:${repository} review-requested:reviewer`,
    per_page: "100",
  })}`;
const row = (full_name: string) => ({ full_name });
const page = (body: unknown, next?: string) =>
  Response.json(
    body,
    next ? { headers: { link: `<https://api.github.com${next}>; rel="next"` } } : {}
  );

function reviewRoutes(repository: string, item: string) {
  return {
    [search(repository)]: {
      total_count: 1,
      incomplete_results: false,
      items: [{ number: 23, pull_request: { html_url: item } }],
    },
    [`/repos/${repository}/pulls/23`]: {
      number: 23,
      html_url: item,
      state: "open",
      requested_reviewers: [{ login: "reviewer" }],
      requested_teams: [],
      head: { sha: revision },
      base: { sha: "b".repeat(40) },
    },
    [`/repos/${repository}/issues/23/events?per_page=100`]: [
      {
        event: "review_requested",
        requested_reviewer: { login: "reviewer" },
        created_at: requested,
      },
    ],
  };
}

interface WakeOptions {
  reconcile?: boolean;
  afterRead?: (path: string) => void;
  wireFault?: { path: string; kind: "malformed" | "cutoff" };
  scope?: Partial<SourceScope>;
  index?: ReadonlyMap<string, string>;
}

type ReviewWake = (
  now: string,
  routes: Record<string, unknown>,
  options?: WakeOptions
) => Promise<{ result: WakeResult; calls: string[]; records: ProxyEntry[] }>;

async function withWake(run: (wake: ReviewWake) => Promise<void>) {
  const directory = mkdtempSync(join(tmpdir(), "review-owner-wide-"));
  try {
    const configPath = join(directory, "owner-proxy.yaml");
    writeFileSync(
      configPath,
      JSON.stringify({
        owner: { github: "reviewer", email: "reviewer@example.com" },
        model: "fixture",
        ledger: join(directory, "ledger.md"),
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "shadow",
          deployments: "off",
        },
        github: { orgs: ["example"] },
      })
    );
    await run(wakeFixture(configPath));
  } finally {
    rmSync(directory, { recursive: true });
  }
}

function wakeFixture(configPath: string): ReviewWake {
  const config = loadConfig(configPath);
  const mode = (project?: string) =>
    project === "github:example/off-by-mode" ? ("off" as const) : ("shadow" as const);
  const scope = { config, mode, excludeProjects: exclusions };
  const initial = [
    newEntry({
      type: "start",
      kind: "proxy",
      at: requested,
      session: "fixture",
      actor: "agent:fixture",
    }),
    newEntry({
      type: "wake",
      kind: "proxy",
      at: "2026-01-04T10:06:00Z",
      session: "fixture",
      actor: "agent:fixture",
      cursor: null,
      full: true,
      full_sources: [kind],
      sources: {},
      work: [],
      running: 0,
      limit: 4,
    }),
  ];
  return async (now, routes, options = {}) => {
    const ledger = openLedger(config.ledger);
    const calls: string[] = [];
    const read: GitHubRead = recordGitHubRead(async (_config, _repository, path) => {
      calls.push(path);
      if (!Object.hasOwn(routes, path)) throw new Error(`Unexpected GitHub read ${path}`);
      const route = routes[path];
      if (options.wireFault?.path === path) recordGitHubFault(path, options.wireFault.kind);
      options.afterRead?.(path);
      return route instanceof Response ? route.clone() : Response.json(route);
    });
    const source = createReviewSource({
      read,
      projects: async () => options.index ?? projects,
      records: () => ledger.readDays(),
    });
    const active = { ...scope, ...options.scope };
    const result = await runWake({
      now: new Date(now),
      reconcile: options.reconcile,
      records: [...initial, ...(await ledger.readDays())],
      alwaysAsk: [],
      sources: [
        {
          kind,
          mode,
          allowsWork: source.scopeWork(active),
          fullFromWaiting: source.fullFromWaiting,
          waiting: (continuation) => source.readWaiting(active, continuation),
          full: (continuation) => source.readFull(active, continuation),
          readGitHubEvent: (event, continuation) =>
            source.readGitHubEvent(active, event, continuation),
        },
      ],
      append: (fields) =>
        ledger.append(
          newEntry({
            ...JSON.parse(JSON.stringify(fields)),
            at: now,
            session: "fixture",
            actor: "agent:fixture",
          })
        ),
      report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
    });
    return { result, calls, records: await ledger.readDays() };
  };
}

for (const reconcile of [false, true]) {
  test(`${reconcile ? "full reconciliation" : "a periodic wake"} finds a dropped review delivery with six excluded mappings`, () =>
    withWake(async (wake) => {
      const routes = reviewRoutes(firstRepo, firstItem);
      const { result, calls, records } = await wake(
        firstWake,
        {
          [list]: [...projects.keys()].map(row).concat(row("example/off-by-mode"), row(firstRepo)),
          ...routes,
        },
        { reconcile }
      );
      expect(result.work).toMatchObject([
        { item: firstItem, project: "github:example/unmapped", revision, arrived: requested },
      ]);
      expect(result.reports).toContainEqual(
        expect.objectContaining({ type: "missed_event", item: firstItem })
      );
      expect(records.findLast(({ type }) => type === "wake")).toMatchObject({ full: reconcile });
      expect(calls).toEqual([list, ...Object.keys(routes)]);
    }));
}

test("project-scoped review discovery searches only admitted mapped repositories", () =>
  withWake(async (wake) => {
    const { result, calls } = await wake(firstWake, reviewRoutes(secondRepo, secondItem), {
      scope: { projects: ["WORK"] },
      index: new Map([...projects, [secondRepo, "WORK"]]),
    });
    expect(result.work).toMatchObject([{ item: secondItem, project: "WORK" }]);
    expect(calls).toEqual(Object.keys(reviewRoutes(secondRepo, secondItem)));
  }));

test("malformed repository rows are reported in the same wake as reviews from both readable pages", () =>
  withWake(async (wake) => {
    const first = reviewRoutes(firstRepo, firstItem);
    const second = reviewRoutes(secondRepo, secondItem);
    const { result, calls } = await wake(
      firstWake,
      {
        [list]: page(
          [null, row("elsewhere/stray"), row("example/../stray"), row("Example/Unmapped")],
          listPageTwo
        ),
        [listPageTwo]: [row(secondRepo)],
        ...first,
        ...second,
      },
      { wireFault: { path: list, kind: "malformed" } }
    );
    expect(result.work.map(({ item }) => item).sort()).toEqual([secondItem, firstItem]);
    const failure = expect.stringMatching(
      /repository list.*example.*page 1.*unreadable or out-of-scope/i
    );
    expect(result.sources[kind]).toMatchObject({
      ok: true,
      count: 2,
      partial: { unread: [failure], failures: [failure] },
    });
    expect(result.reports).toContainEqual(
      expect.objectContaining({
        type: "source_unreadable",
        message: expect.stringContaining("page 1"),
      })
    );
    expect(calls.sort()).toEqual(
      [list, listPageTwo, ...Object.keys(first), ...Object.keys(second)].sort()
    );
  }));

const pageFailures = [
  ["HTTP 503", () => new Response(null, { status: 503 })],
  ["did not return a list", () => Response.json({ repositories: [row(secondRepo)] })],
  ["invalid next page", () => page([row(secondRepo)], `${list}&page=4`)],
] as const;

for (const [failure, response] of pageFailures) {
  test(`a repository-list page with ${failure} preserves work and retries the unread page`, () =>
    withWake(async (wake) => {
      const first = reviewRoutes(firstRepo, firstItem);
      const initial = await wake(
        firstWake,
        {
          [list]: page([row(firstRepo)], listPageTwo),
          [listPageTwo]: response(),
          ...first,
        },
        { reconcile: true }
      );
      expect(initial.result.work).toMatchObject([{ item: firstItem }]);
      expect(initial.result.sources[kind]).toMatchObject({
        ok: true,
        count: 1,
        partial: { failures: [expect.stringContaining(failure)] },
      });
      expect(initial.result.reports).toContainEqual(
        expect.objectContaining({
          type: "source_unreadable",
          message: expect.stringContaining(failure),
        })
      );
      expect(initial.calls.sort()).toEqual([list, listPageTwo, ...Object.keys(first)].sort());
      expect(initial.records.findLast(({ type }) => type === "wake")).toMatchObject({
        full: false,
      });

      const resumed = await wake(
        secondWake,
        {
          [listPageTwo]: [row(secondRepo)],
          ...first,
          ...reviewRoutes(secondRepo, secondItem),
        },
        { reconcile: true }
      );
      expect(resumed.result.sources[kind]).toMatchObject({ ok: true, count: 1 });
      expect(resumed.result.sources[kind]).not.toHaveProperty("partial");
      expect(resumed.result.work.map(({ item }) => item).sort()).toEqual([secondItem, firstItem]);
      expect(resumed.calls.filter((path) => path.startsWith("/orgs/"))).toEqual([listPageTwo]);
      expect(resumed.records.findLast(({ type }) => type === "wake")).toMatchObject({ full: true });
    }));
}

test("a wake resumes the repository list at its saved page after four minutes", () =>
  withWake(async (wake) => {
    let elapsed = 0;
    const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
    try {
      const first = reviewRoutes(firstRepo, firstItem);
      const initial = await wake(
        firstWake,
        {
          [list]: page([row(firstRepo)], listPageTwo),
          ...first,
        },
        {
          afterRead: (path) => {
            if (path === firstEvents) elapsed = 4 * 60_000;
          },
          reconcile: true,
          wireFault: { path: list, kind: "cutoff" },
        }
      );
      expect(initial.result.work).toMatchObject([{ item: firstItem }]);
      expect(initial.result.sources[kind]).toMatchObject({
        ok: true,
        count: 1,
        partial: { unread: [expect.stringMatching(/repository list.*example.*page 2/i)] },
      });
      expect(initial.result.reports.map(({ type }) => type)).not.toContain("source_unreadable");
      expect(initial.calls).toEqual([list, ...Object.keys(first)]);
      expect(initial.records.findLast(({ type }) => type === "wake")).toMatchObject({
        full: false,
      });

      elapsed = 0;
      const second = reviewRoutes(secondRepo, secondItem);
      const resumed = await wake(
        secondWake,
        { [listPageTwo]: [row(secondRepo)], ...second },
        { reconcile: true }
      );
      expect(resumed.result.sources[kind]).toMatchObject({
        ok: true,
        count: 1,
        population_count: 2,
      });
      expect(resumed.result.sources[kind]).not.toHaveProperty("partial");
      expect(resumed.result.work.map(({ item }) => item).sort()).toEqual([secondItem, firstItem]);
      expect(resumed.calls).toEqual([listPageTwo, ...Object.keys(second)]);
      expect(resumed.records.findLast(({ type }) => type === "wake")).toMatchObject({ full: true });
    } finally {
      clock.mockRestore();
    }
  }));
