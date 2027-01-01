import { afterEach, expect, test } from "bun:test";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import type { GitHubReadObservation } from "../../../skills/owner-proxy/scripts/kinds/github/source-observation.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { field } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { withWakeDeadline } from "../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";
import {
  runWake,
  type WakeEntry,
  type WakeResult,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { githubWakeReads } from "./fixtures/github-wake-reads.ts";
import {
  assertGitHubWireRequests,
  recordGitHubFault,
  recordGitHubRead,
} from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const kind = "code_owner_reviews";
const firstRepo = "example/unmapped";
const secondRepo = "example/another";
const excluded = "example/excluded";
const revision = "a".repeat(40);
const start = "2026-01-04T10:00:00.000Z";
const requested = "2026-01-04T10:05:00.000Z";
const firstWake = "2026-01-04T10:10:00.000Z";
const secondWake = "2026-01-04T10:15:00.000Z";
const team = { slug: "reviewers", organization: { login: "example" } };
const listing = "/orgs/example/repos?type=all&per_page=100";
const listPageTwo = `${listing}&page=2`;
const budget = 4 * 60_000;
const reviewMode = () => "shadow" as const;
const firstItem = item(firstRepo, 23);
const secondItem = item(secondRepo, 24);
const teamItem = item(firstRepo, 25);

function item(repository: string, number: number) {
  return `https://github.com/${repository}/pull/${number}`;
}

function match(repository: string, number: number) {
  return { number, pull_request: { html_url: item(repository, number) } };
}

function search(boundary: string, reviewer = "review-requested:reviewer") {
  return `/search/issues?${new URLSearchParams({ q: `is:pr is:open ${boundary} ${reviewer}`, per_page: "100" })}`;
}

function events(repository: string, number: number) {
  return `/repos/${repository}/issues/${number}/events?per_page=100`;
}

function page(body: unknown, next?: string) {
  return Response.json(
    body,
    next ? { headers: { link: `<https://api.github.com${next}>; rel="next"` } } : {}
  );
}

function searchPage(count: number, items: unknown[], next?: string) {
  return page({ total_count: count, incomplete_results: false, items }, next);
}

function arrival(at = requested, teamReview = false) {
  return {
    event: "review_requested",
    ...(teamReview ? { requested_team: team } : { requested_reviewer: { login: "reviewer" } }),
    created_at: at,
  };
}

function pullRoutes(repository: string, number: number, teamReview = false, open = true) {
  return {
    [`/repos/${repository}/pulls/${number}`]: {
      number,
      html_url: item(repository, number),
      state: open ? "open" : "closed",
      requested_reviewers: teamReview ? [] : [{ login: "reviewer" }],
      requested_teams: teamReview ? [team] : [],
      head: { sha: revision },
      base: { sha: "b".repeat(40) },
    },
    ...(open && { [events(repository, number)]: [arrival(requested, teamReview)] }),
  };
}

const github: ProxyConfig["github"] = {
  orgs: ["example"],
  teams: [],
  deploy_repositories: [firstRepo, secondRepo],
};
const config = {
  owner: { github: "reviewer", email: "reviewer@example.test" },
  github,
} as ProxyConfig;
const scope: SourceScope = { config, mode: reviewMode };
const overflowScope = {
  ...scope,
  config: { ...config, github: { ...config.github, teams: ["example/reviewers"] } },
  excludeProjects: ["OFF"],
};
const overflowIndex = new Map([[excluded, "OFF"]]);
const organizationSearch = search(`org:example -repo:${excluded}`);
const organizationTeamSearch = search(
  `org:example -repo:${excluded}`,
  "team-review-requested:example/reviewers"
);

function routedRead(
  routes: Record<string, unknown>,
  onRead?: (path: string, transportMs?: number) => void
) {
  const calls: string[] = [];
  const read: GitHubRead = recordGitHubRead(
    async (_config, _repository, path, _accept, transportMs) => {
      calls.push(path);
      if (!Object.hasOwn(routes, path)) throw new Error(`Unexpected GitHub request ${path}`);
      onRead?.(path, transportMs);
      const route = await routes[path];
      return route instanceof Response ? route.clone() : Response.json(route);
    }
  );
  return { read, calls };
}

function reviews(
  read: GitHubRead,
  active = scope,
  index: ReadonlyMap<string, string> = new Map(),
  remainingMs?: () => number
): WakeScope {
  const source = createReviewSource({
    read,
    projects: async () => index,
    records: async () => [],
    remainingMs,
  });
  return {
    kind,
    mode: reviewMode,
    fullFromWaiting: source.fullFromWaiting,
    ...githubWakeReads(source, active),
  };
}

interface Receipt {
  id: string;
  failure: ProxyFailure;
}

type TestWake = (source: WakeScope, now?: string, reconcile?: boolean) => Promise<WakeResult>;

async function withWake(
  sourceKind: string,
  run: (wake: TestWake, received: Receipt[], records: WakeEntry[]) => Promise<void>
) {
  const records: WakeEntry[] = [
    { id: "start", kind: "proxy", type: "start", at: start },
    {
      id: "full",
      kind: "proxy",
      type: "wake",
      at: start,
      full: true,
      full_sources: [sourceKind],
      sources: {},
    },
  ];
  const received: Receipt[] = [];
  const owner = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/owner-notices")
        return new Response(null, { status: 404 });
      const failure = (await request.json()) as ProxyFailure;
      const key = request.headers.get("idempotency-key");
      if (!key || failure.key !== key) return new Response(null, { status: 400 });
      const receipt = received.find((row) => row.failure.key === key) ?? {
        id: `owner-receipt-${received.length + 1}`,
        failure,
      };
      if (!received.includes(receipt)) received.push(receipt);
      return Response.json({ id: receipt.id }, { status: 201 });
    },
  });
  try {
    await run(
      (source, now = firstWake, reconcile = false) =>
        runWake({
          now: new Date(now),
          reconcile,
          records,
          sources: [source],
          alwaysAsk: [],
          async append(fields) {
            const row = { ...fields, id: String(records.length), at: now };
            records.push(row);
            return row;
          },
          async report(failure) {
            const response = await fetch(new URL("/owner-notices", owner.url), {
              method: "POST",
              headers: { "content-type": "application/json", "idempotency-key": failure.key ?? "" },
              body: JSON.stringify(failure),
            });
            const receipt = response.ok ? await response.json() : undefined;
            if (typeof receipt?.id !== "string")
              throw new Error("The owner sink returned no receipt");
            return { ownerDelivered: true, errors: [], pending: [] };
          },
        }),
      received,
      records
    );
  } finally {
    owner.stop(true);
  }
}

for (const reconcile of [false, true]) {
  test(`${reconcile ? "full reconciliation" : "periodic discovery"} finds reviews beyond the organization search cap`, () =>
    withWake(kind, async (wake, _received, records) => {
      const { read, calls } = routedRead({
        [organizationSearch]: searchPage(
          1_001,
          [match(firstRepo, 23)],
          `${organizationSearch}&page=2`
        ),
        [organizationTeamSearch]: searchPage(1, [match(firstRepo, 25)]),
        [listing]: page([{ full_name: firstRepo }, { full_name: excluded }], listPageTwo),
        [listPageTwo]: [{ full_name: secondRepo }],
        [search(`repo:${firstRepo}`)]: searchPage(0, []),
        [search(`repo:${secondRepo}`)]: searchPage(1, [match(secondRepo, 24)]),
        ...pullRoutes(firstRepo, 23),
        ...pullRoutes(firstRepo, 25, true),
        ...pullRoutes(secondRepo, 24),
      });
      const result = await wake(reviews(read, overflowScope, overflowIndex), firstWake, reconcile);
      expect(result.work.map(({ item }) => item).sort()).toEqual([secondItem, firstItem, teamItem]);
      expect(result.work).toEqual(
        expect.arrayContaining([
          expect.objectContaining({
            item: firstItem,
            project: `github:${firstRepo}`,
            arrived: requested,
          }),
          expect.objectContaining({
            item: teamItem,
            project: `github:${firstRepo}`,
            arrived: requested,
          }),
          expect.objectContaining({
            item: secondItem,
            project: `github:${secondRepo}`,
            arrived: requested,
          }),
        ])
      );
      expect(result.sources[kind]).toMatchObject({ ok: true, count: 3 });
      expect(result.sources[kind]).not.toHaveProperty("partial");
      expect(records.at(-1)).toMatchObject({ type: "wake", full: reconcile });
      expect(
        calls.filter((path) => path.startsWith("/search") || path.startsWith("/orgs"))
      ).toEqual([
        organizationSearch,
        organizationTeamSearch,
        listing,
        search(`repo:${firstRepo}`),
        listPageTwo,
        search(`repo:${secondRepo}`),
      ]);
    }));
}

test("an organization search with exactly 1000 matches keeps its next page without enumerating repositories", async () => {
  let elapsed = 0;
  const direct = search("org:example");
  const rows = Array.from({ length: 100 }, (_, i) => match(firstRepo, 23 + i));
  const closed = Array.from({ length: 99 }, (_, i) => pullRoutes(firstRepo, 24 + i, false, false));
  const { read, calls } = routedRead(
    {
      [direct]: searchPage(1_000, rows, `${direct}&page=2`),
      ...pullRoutes(firstRepo, 23),
      ...Object.assign({}, ...closed),
    },
    (path) => {
      if (path === `/repos/${firstRepo}/pulls/122`) elapsed = budget;
    }
  );
  const result = await reviews(read, scope, new Map(), () => budget - elapsed).waiting();
  expect(result).toMatchObject({
    ok: true,
    items: [{ item: firstItem, arrived: requested }],
    partial: {
      continuation: {
        cursors: {
          "is:pr is:open org:example review-requested:reviewer": { count: 1_000, page: 2 },
        },
      },
    },
  });
  expect(calls.filter((path) => path.startsWith("/search") || path.startsWith("/orgs"))).toEqual([
    direct,
  ]);
});

for (const reconcile of [false, true]) {
  const lane = reconcile ? "full reconciliation" : "periodic discovery";
  const direct = search("org:example");
  const later = `${direct}&page=2`;
  const firstPull = pullRoutes(firstRepo, 23, false, false);

  test(`${lane} restarts a review search whose result count changed at the saved page`, () =>
    withWake(kind, async (wake) => {
      const initial = routedRead({
        [direct]: searchPage(2, [match(firstRepo, 23)], later),
        [later]: new Response(null, { status: 503 }),
        ...firstPull,
      });
      const first = await wake(reviews(initial.read), firstWake, reconcile);
      expect(first.sources[kind]).toMatchObject({
        ok: true,
        count: 0,
        partial: {
          continuation: {
            cursors: {
              "is:pr is:open org:example review-requested:reviewer": { count: 2, page: 2 },
            },
          },
        },
      });

      const changedPage = searchPage(3, [match(secondRepo, 24), match(firstRepo, 25)]);
      const changed = routedRead({ [later]: changedPage });
      const second = await wake(reviews(changed.read), secondWake, reconcile);
      expect(changed.calls).toEqual([later]);
      expect(field(field(second.sources[kind]?.partial, "continuation"), "cursors")).toEqual({});
      expect(second.sources[kind]).toMatchObject({
        ok: true,
        count: 0,
        partial: { failures: [expect.stringMatching(/count changed/)] },
      });
      expect(second.work).toEqual([]);

      const fresh = routedRead({
        [direct]: searchPage(3, [match(firstRepo, 23)], later),
        [later]: changedPage,
        ...pullRoutes(secondRepo, 24),
        ...pullRoutes(firstRepo, 25),
      });
      const third = await wake(reviews(fresh.read), "2026-01-04T10:20:00.000Z", reconcile);
      expect(fresh.calls.filter((path) => path.startsWith("/search/"))).toEqual([direct, later]);
      expect(third.sources[kind]).toMatchObject({ ok: true, count: 2 });
      expect(third.sources[kind]).not.toHaveProperty("partial");
      expect(third.work.map(({ item }) => item).sort()).toEqual([secondItem, teamItem]);
    }));

  test(`${lane} refreshes a completed sibling while the saved review search page fails again`, () =>
    withWake(kind, async (wake) => {
      const teamSearch = search("org:example", "team-review-requested:example/reviewers");
      const active = {
        ...scope,
        config: { ...config, github: { ...github, teams: ["example/reviewers"] } },
      };
      const initial = routedRead({
        [direct]: searchPage(2, [match(firstRepo, 23)], later),
        [later]: new Response(null, { status: 503 }),
        [teamSearch]: searchPage(0, []),
        ...firstPull,
      });
      const first = await wake(reviews(initial.read, active), firstWake, reconcile);
      expect(initial.calls.filter((path) => path.startsWith("/search/"))).toEqual([
        direct,
        teamSearch,
        later,
      ]);
      expect(first.sources[kind]).toMatchObject({
        ok: true,
        count: 0,
        partial: {
          continuation: {
            cursors: {
              "is:pr is:open org:example review-requested:reviewer": { count: 2, page: 2 },
            },
          },
        },
      });

      const next = routedRead({
        [later]: new Response(null, { status: 503 }),
        [teamSearch]: searchPage(1, [match(firstRepo, 25)]),
        ...pullRoutes(firstRepo, 25, true),
      });
      const second = await wake(reviews(next.read, active), secondWake, reconcile);
      expect(next.calls.filter((path) => path.startsWith("/search/"))).toEqual([later, teamSearch]);
      expect(second.sources[kind]).toMatchObject({
        ok: true,
        count: 1,
        partial: expect.any(Object),
      });
      expect(second.work.map(({ item }) => item)).toEqual([teamItem]);
    }));
}

async function withInFlightCutoff(
  preceding: string,
  cutoff: string,
  run: (
    delay: Promise<Response>,
    onRead: (path: string) => void,
    resume: () => void,
    remainingMs: () => number
  ) => Promise<void>
) {
  let elapsed = 0;
  const pending = Promise.withResolvers<Response>();
  try {
    await run(
      pending.promise,
      (path) => {
        if (path === preceding) elapsed = budget - 15;
        if (path === cutoff) {
          recordGitHubFault(path, "cutoff");
          elapsed = budget;
        }
      },
      () => {
        elapsed = 0;
      },
      () => budget - elapsed
    );
  } finally {
    pending.resolve(Response.json([]));
  }
}

function expectNotice(received: Receipt[], label: RegExp) {
  expect(received.filter(({ failure }) => failure.type === "source_unreadable")).toEqual([
    {
      id: expect.stringMatching(/^owner-receipt-/),
      failure: expect.objectContaining({
        key: expect.any(String),
        message: expect.stringMatching(label),
      }),
    },
  ]);
}

for (const overflow of [false, true]) {
  test(`a periodic ${overflow ? "overflow" : "six-exclusion"} listing reports an in-flight cutoff and resumes from that page`, () =>
    withWake(kind, (wake, received) =>
      withInFlightCutoff(
        events(firstRepo, 23),
        listPageTwo,
        async (delay, onRead, resume, remainingMs) => {
          const observations: GitHubReadObservation[] = [];
          const index = overflow
            ? overflowIndex
            : new Map(Array.from({ length: 6 }, (_, i) => [`example/excluded-${i}`, `OFF${i}`]));
          const active = {
            ...(overflow ? overflowScope : { ...scope, excludeProjects: [...index.values()] }),
            observeGitHubRead: (entry: GitHubReadObservation) => observations.push(entry),
          };
          const organizationRoutes = overflow
            ? {
                [organizationSearch]: searchPage(1_001, [match(firstRepo, 23)]),
                [organizationTeamSearch]: searchPage(1, [match(firstRepo, 25)]),
                ...pullRoutes(firstRepo, 25, true),
              }
            : {};
          const runSource = (read: GitHubRead, now = firstWake) =>
            overflow
              ? withWakeDeadline(
                  { deadlineMs: budget + 35_000, monotonicNow: () => budget - remainingMs() },
                  () => wake(reviews(read, active, index), now)
                )
              : wake(reviews(read, active, index, remainingMs), now);
          let interruptedReadBudget: number | undefined;
          const initial = routedRead(
            {
              ...organizationRoutes,
              [listing]: page([{ full_name: firstRepo }], listPageTwo),
              [search(`repo:${firstRepo}`)]: searchPage(1, [match(firstRepo, 23)]),
              [listPageTwo]: delay,
              ...pullRoutes(firstRepo, 23),
            },
            (path, transportMs) => {
              if (path === listPageTwo) interruptedReadBudget = transportMs;
              onRead(path);
            }
          );
          const first = await runSource(initial.read);
          const verified = overflow ? [firstItem, teamItem] : [firstItem];
          expect(initial.calls.at(-1)).toBe(listPageTwo);
          expect(interruptedReadBudget).toBe(15);
          expect(first.work.map(({ item }) => item).sort()).toEqual(verified);
          expectNotice(received, /repository list.*org:example page 2.*deadline/i);
          expect(observations.filter(({ path }) => path.startsWith("/orgs/"))).toEqual([
            { path: listing },
            { path: listPageTwo, error: expect.stringMatching(/org:example page 2.*deadline/i) },
          ]);
          expect(first.sources[kind]).toMatchObject({
            ok: true,
            partial: { failures: [expect.stringContaining("page 2")] },
          });
          resume();
          const next = routedRead({
            [listPageTwo]: [{ full_name: secondRepo }],
            [search(`repo:${secondRepo}`)]: searchPage(1, [match(secondRepo, 24)]),
            ...pullRoutes(secondRepo, 24),
          });
          const second = await runSource(next.read, secondWake);
          expect(second.sources[kind]).toMatchObject({
            ok: true,
            count: 1,
            population_count: verified.length + 1,
          });
          expect(second.sources[kind]).not.toHaveProperty("partial");
          expect(second.work.map(({ item }) => item).sort()).toEqual([secondItem, ...verified]);
          expect(next.calls).toEqual([
            listPageTwo,
            search(`repo:${secondRepo}`),
            ...Object.keys(pullRoutes(secondRepo, 24)),
          ]);
          expect(observations.filter(({ path }) => path === listPageTwo).at(-1)).toEqual({
            path: listPageTwo,
          });
        }
      )
    ));
}

test("periodic review search observes HTTP, decoder failure, and recovery at one exact repo route", async () => {
  const path = search(`repo:${firstRepo}`);
  const observed: GitHubReadObservation[] = [];
  const active = {
    ...scope,
    projects: ["WORK"],
    observeGitHubRead: (entry: GitHubReadObservation) => observed.push(entry),
  };
  const index = new Map([[firstRepo, "WORK"]]);
  const malformed = { total_count: 0, incomplete_results: false, items: null };
  for (const body of [new Response(null, { status: 503 }), malformed, searchPage(0, [])]) {
    const { read } = routedRead({ [path]: body });
    await reviews(read, active, index).waiting();
  }
  expect(observed).toEqual([
    { path, error: expect.stringMatching(/repo:example\/unmapped.*HTTP 503/) },
    { path, error: expect.stringMatching(/repo:example\/unmapped.*incomplete/) },
    { path },
  ]);
});

test("named review history observes only pages actually decoded after resuming an in-flight cutoff", () => {
  const pullPath = `/repos/${firstRepo}/pulls/23`;
  const historyPath = events(firstRepo, 23);
  const nextPage = `${historyPath}&page=2`;
  const pull = pullRoutes(firstRepo, 23)[pullPath];
  const observed: GitHubReadObservation[] = [];
  const active = {
    ...scope,
    observeGitHubRead: (entry: GitHubReadObservation) => observed.push(entry),
  };
  const delivery = {
    repository: firstRepo,
    number: 23,
    at: firstWake,
    action: "review_requested" as const,
  };
  return withInFlightCutoff(historyPath, nextPage, async (delay, onRead, resume, remainingMs) => {
    const initial = routedRead(
      {
        [pullPath]: pull,
        [historyPath]: page([arrival()], nextPage),
        [nextPage]: delay,
      },
      onRead
    );
    const source = createReviewSource({
      read: initial.read,
      projects: async () => new Map(),
      remainingMs,
    });
    const first = await source.readGitHubEvent(active, delivery);
    expect(first.item).toBeNull();
    expect(first.continuation).toMatchObject({ page: 2 });
    expect(observed.splice(0)).toEqual([
      { item: firstItem, path: pullPath },
      { item: firstItem, path: historyPath },
      {
        item: firstItem,
        path: nextPage,
        error: expect.stringMatching(/example\/unmapped#23.*deadline/i),
      },
    ]);
    resume();
    const next = routedRead({ [pullPath]: pull, [nextPage]: [{ event: "labeled" }] });
    const resumed = await createReviewSource({
      read: next.read,
      projects: async () => new Map(),
      records: async () => [],
    }).readGitHubEvent(active, delivery, first.continuation);
    expect(resumed.item).toMatchObject({ item: firstItem, arrived: requested });
    expect(observed).toEqual([
      { item: firstItem, path: pullPath },
      { item: firstItem, path: nextPage },
    ]);
  });
});

test.each(["HTTP 503", "malformed"] as const)(
  "named review history keeps a decoded first page after page two is %s",
  async (fault) => {
    const pullPath = `/repos/${firstRepo}/pulls/23`;
    const historyPath = events(firstRepo, 23);
    const nextPage = `${historyPath}&page=2`;
    const pull = pullRoutes(firstRepo, 23)[pullPath];
    const delivery = {
      repository: firstRepo,
      number: 23,
      at: firstWake,
      action: "review_requested",
    };
    const read = (responses: Record<string, unknown>) => {
      const transport = routedRead({ [pullPath]: pull, ...responses });
      const source = createReviewSource({
        read: transport.read,
        projects: async () => new Map(),
        records: async () => [],
      });
      return {
        calls: transport.calls,
        observe: (saved?: unknown) => source.readGitHubEvent(scope, delivery, saved),
      };
    };
    const initial = read({
      [historyPath]: page([arrival()], nextPage),
      [nextPage]: fault === "HTTP 503" ? new Response(null, { status: 503 }) : [null],
    });
    const failure = await initial.observe();
    expect(initial.calls).toEqual([pullPath, historyPath, nextPage]);
    expect(failure.item).toMatchObject({ item: firstItem, arrived: null });
    expect(failure.continuation).toMatchObject({ page: 2 });

    const retry = read({ [nextPage]: [{ event: "labeled" }] });
    const recovered = await retry.observe(failure.continuation);
    expect(retry.calls).toEqual([pullPath, nextPage]);
    expect(recovered.item).toMatchObject({ item: firstItem, arrived: requested });
  }
);

test("interrupted review request history reports the pull and resumes at the unread page", () => {
  const firstEvents = events(firstRepo, 23);
  const lastEvents = `${firstEvents}&page=2`;
  return withWake(kind, (wake, received) =>
    withInFlightCutoff(firstEvents, lastEvents, async (delay, onRead, resume, remainingMs) => {
      const direct = search("org:example");
      const pulls = pullRoutes(firstRepo, 23);
      const initial = routedRead(
        {
          [direct]: searchPage(1, [match(firstRepo, 23)]),
          ...pulls,
          [firstEvents]: page([arrival()], lastEvents),
          [lastEvents]: delay,
        },
        onRead
      );
      const first = await wake(reviews(initial.read, scope, new Map(), remainingMs));
      expect(first.work).toEqual([]);
      expect(initial.calls.at(-1)).toBe(lastEvents);
      expectNotice(received, /example\/unmapped#23.*deadline/i);
      resume();
      const pullPath = `/repos/${firstRepo}/pulls/23`;
      const next = routedRead({
        [pullPath]: pulls[pullPath],
        [lastEvents]: [{ event: "labeled" }],
        [direct]: searchPage(1, [match(firstRepo, 23)]),
      });
      const second = await wake(reviews(next.read), secondWake);
      expect(second.work).toMatchObject([{ item: firstItem, arrived: requested }]);
      expect(second.sources[kind]).not.toHaveProperty("partial");
      expect(next.calls).toEqual([pullPath, lastEvents, direct]);
    })
  );
});

test("deployment discovery reports the repository with an in-flight cutoff and resumes there", () => {
  const endpoint = "/actions/runs?status=waiting&per_page=100";
  const firstPath = `/repos/${firstRepo}${endpoint}`;
  const secondPath = `/repos/${secondRepo}${endpoint}`;
  const empty = { total_count: 0, workflow_runs: [] };
  const deploymentKind = "deployments";
  const observed: GitHubReadObservation[] = [];
  const active = {
    ...scope,
    observeGitHubRead: (entry: GitHubReadObservation) => observed.push(entry),
  };
  function deployments(read: GitHubRead, remainingMs: () => number): WakeScope {
    const source = createDeploymentSource(read, async () => new Map(), undefined, remainingMs);
    return {
      kind: deploymentKind,
      mode: reviewMode,
      ...githubWakeReads(source, active),
    };
  }
  return withWake(deploymentKind, (wake, received) =>
    withInFlightCutoff(firstPath, secondPath, async (delay, onRead, resume, remainingMs) => {
      const initial = routedRead({ [firstPath]: empty, [secondPath]: delay }, onRead);
      const first = await wake(deployments(initial.read, remainingMs));
      expect(initial.calls).toEqual([firstPath, secondPath]);
      expectNotice(received, /example\/another.*deadline/i);
      expect(observed.splice(0)).toEqual([
        { path: firstPath },
        { path: secondPath, error: expect.stringMatching(/example\/another.*deadline/i) },
      ]);
      expect(first.sources[deploymentKind]).toMatchObject({
        ok: true,
        partial: { failures: [expect.stringContaining(secondRepo)] },
      });
      resume();
      const next = routedRead({ [secondPath]: empty });
      const second = await wake(deployments(next.read, remainingMs), secondWake);
      expect(second.sources[deploymentKind]).toMatchObject({
        ok: true,
        count: 0,
        emptyConfirmed: true,
      });
      expect(second.sources[deploymentKind]).not.toHaveProperty("partial");
      expect(next.calls).toEqual([secondPath]);
      expect(observed).toEqual([{ path: secondPath }]);
    })
  );
});
