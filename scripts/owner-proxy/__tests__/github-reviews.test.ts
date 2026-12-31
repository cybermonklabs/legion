import { afterEach, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { prepareReviewPackets } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/packets.ts";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  runWake,
  type WakeEntry,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const repository = "example/managed";
const item = "https://github.com/example/managed/pull/23";
const path = "/repos/example/managed/pulls/23";
const head = "a".repeat(40);
const base = "b".repeat(40);
const decisionId = "8416cb2d-428a-45a6-b588-d1ca72f5f1f3";
const created = "2026-01-02T10:05:00Z";
const requested = "2026-01-04T10:05:00Z";
const updated = "2026-01-06T10:05:00Z";
function reviewConfig() {
  const directory = mkdtempSync(join(tmpdir(), "review-config-"));
  const configPath = join(directory, "owner-proxy.yaml");
  try {
    writeFileSync(
      configPath,
      JSON.stringify({
        owner: { github: "reviewer", email: "reviewer@example.com" },
        ledger: join(directory, "ledger.md"),
        model: "fixture",
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "shadow",
          deployments: "off",
        },
        github: { orgs: ["example"], teams: ["example/storage"] },
      })
    );
    return loadConfig(configPath);
  } finally {
    rmSync(directory, { recursive: true });
  }
}

const config = reviewConfig();
const projects = new Map([
  [repository, "WORK"],
  ["example/disabled", "COLD"],
  ["elsewhere/managed", "ELSE"],
]);
const team = { slug: "storage", organization: { login: "example" } };
const pull = {
  number: 23,
  html_url: item,
  user: { login: "author" },
  state: "open",
  draft: false,
  created_at: created,
  updated_at: updated,
  requested_reviewers: [],
  requested_teams: [team],
  head: { sha: head, repo: { full_name: repository } },
  base: { sha: base, repo: { full_name: repository } },
  title: "Hidden title recommendation",
  body: `Hidden body recommendation. dispatch://WORK-5/ask/${decisionId}`,
  changed_files: 2,
  additions: 2,
  deletions: 1,
};
const work: WorkItem = {
  kind: "code_owner_reviews",
  item,
  entry_id: "entry",
  reason: "new",
  revision: head,
  arrived: requested,
  free_at: null,
  project: "WORK",
  mode: "shadow",
};
const owned = {
  filename: "src/api.ts",
  status: "modified",
  additions: 1,
  deletions: 1,
  changes: 2,
  patch: "@@ -1 +1 @@\n-old code\n+new code",
};
const outside = {
  filename: "infra/credentials.ts",
  status: "added",
  additions: 1,
  deletions: 0,
  changes: 1,
  patch: "@@ -0,0 +1 @@\n+revokeCredential()",
};
const issueEvents = `/repos/${repository}/issues/23/events?per_page=100`;

function github(routes: Record<string, unknown>) {
  const calls: string[] = [];
  const read: GitHubRead = recordGitHubRead(async (_config, _repository, request) => {
    calls.push(request);
    if (!Object.hasOwn(routes, request)) throw new Error(`Unexpected GitHub read ${request}`);
    const value = routes[request];
    return value instanceof Response ? value.clone() : Response.json(value);
  });
  return { read, calls };
}

function discovery(routes: Record<string, unknown>, records: ProxyEntry[] = []) {
  const { calls, read } = github(routes);
  const source = createReviewSource({
    read,
    projects: async () => projects,
    records: async () => records,
  });
  return { calls, source };
}

const search = (boundary: string, reviewer: string) =>
  `/search/issues?${new URLSearchParams({ q: `is:pr is:open ${boundary} ${reviewer}`, per_page: "100" })}`;
const direct = "review-requested:reviewer";
const teamReviewer = "team-review-requested:example/storage";
const directSearch = search("repo:example/managed", direct);
const teamSearch = search("repo:example/managed", teamReviewer);
const noReviews = { total_count: 0, incomplete_results: false, items: [] };
const reviewMatch = {
  total_count: 1,
  incomplete_results: false,
  items: [{ number: 23, html_url: item, pull_request: { html_url: item } }],
};
const scope = { config, projects: ["WORK"], mode: () => "shadow" as const };
const requestEvent = { repository, number: 23, action: "review_requested", at: updated };
const teamRequest = [{ event: "review_requested", requested_team: team, created_at: requested }];
const receipt: ProxyEntry = {
  type: "principle_update",
  kind: "proxy",
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
  at: created,
  session: "session",
  actor: "agent:session",
  destination: "github",
  link: item,
  principle_id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
};
const waitingRoutes = {
  [directSearch]: noReviews,
  [teamSearch]: reviewMatch,
  [path]: pull,
  [issueEvents]: teamRequest,
};

function reviewWake(
  routes: Record<string, unknown>,
  prior: ProxyEntry[] = [],
  alwaysAsk: string[] = []
) {
  const { source } = discovery(routes, prior);
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at: requested },
    ...prior,
  ];
  const notices: string[] = [];
  const execute = (now: string) =>
    runWake({
      now: new Date(now),
      records: [...records],
      alwaysAsk,
      sources: [
        {
          kind: "code_owner_reviews",
          mode: () => "shadow",
          waiting: () => source.readWaiting(scope),
          full: () => source.readFull(scope),
        },
      ],
      append: async (fields) => {
        const entry = { ...fields, id: String(records.length), at: now } as WakeEntry;
        records.push(entry);
        return entry;
      },
      report: async ({ type }) => {
        notices.push(type);
        return { ownerDelivered: true, errors: [], pending: [] };
      },
    });
  return { records, notices, execute };
}

test("a configured team request is listed at its request time and current head", async () => {
  const { source, calls } = discovery({
    ...waitingRoutes,
    [issueEvents]: [...teamRequest, { event: "labeled", created_at: updated }],
  });
  const result = await source.readWaiting(scope);
  expect<unknown>(result).toEqual({
    ok: true,
    count: 1,
    items: [
      {
        item,
        project: "WORK",
        revision: head,
        arrived: requested,
        source_observed_at: "2026-12-31T12:00:00.000Z",
      },
    ],
  });
  expect(calls).toEqual([directSearch, teamSearch, path, issueEvents]);
});

test("discovers all 100 eligible reviews even when verification takes more than 200 reads", async () => {
  const matches = Array.from({ length: 100 }, (_, index) => {
    const number = index + 1;
    const html_url = `https://github.com/${repository}/pull/${number}`;
    return { number, html_url, pull_request: { html_url } };
  });
  const routes: Record<string, unknown> = {
    [directSearch]: noReviews,
    [teamSearch]: { total_count: 100, incomplete_results: false, items: matches },
  };
  for (const { number, html_url } of matches) {
    routes[`/repos/${repository}/pulls/${number}`] = { ...pull, number, html_url };
    routes[`/repos/${repository}/issues/${number}/events?per_page=100`] = teamRequest;
  }
  const { records, execute } = reviewWake(routes);
  const result = await execute("2026-01-04T10:06:00Z");
  expect(result.sources.code_owner_reviews).toMatchObject({ ok: true, count: 100 });
  expect(records.filter(({ type }) => type === "found").map(({ item }) => item)).toEqual(
    matches.map(({ html_url }) => html_url)
  );
});

async function reviewDeadlineCase(closeLast: boolean) {
  const directory = mkdtempSync(join(tmpdir(), "review-resume-"));
  const ledgerPath = join(directory, "ledger.md");
  const url = (number: number) => `https://github.com/example/managed/pull/${number}`;
  let elapsed = 0;
  const notices: string[] = [];
  const findings: ProxyEntry[] = [
    newEntry({
      type: "start",
      kind: "proxy",
      at: requested,
      session: "review-resume",
      actor: "agent:review-resume",
    }),
  ];

  async function wake(now: string, numbers: number[], verifiedByDeadline: number, closed?: number) {
    elapsed = 0;
    const matches = numbers.map((number) => ({
      number,
      pull_request: { html_url: url(number) },
    }));
    const routes: Record<string, unknown> = {
      [directSearch]: noReviews,
      [teamSearch]: { total_count: numbers.length, incomplete_results: false, items: matches },
    };
    for (const number of numbers) {
      routes[`/repos/${repository}/pulls/${number}`] = {
        ...pull,
        number,
        html_url: url(number),
        state: number === closed ? "closed" : "open",
      };
      routes[`/repos/${repository}/issues/${number}/events?per_page=100`] = teamRequest;
    }
    const ledger = openLedger(ledgerPath);
    const provider = github(routes);
    const { promise: deadline, resolve: reachedDeadline } = Promise.withResolvers<void>();
    let verified = 0;
    const source = createReviewSource({
      projects: async () => projects,
      records: () => ledger.readDays(),
      remainingMs: () => 4 * 60_000 - elapsed,
      read: async (...args) => {
        if (verifiedByDeadline === 99 && args[2] === `/repos/${repository}/pulls/100`)
          await deadline;
        const response = await provider.read(...args);
        if (args[2].includes("/events?") && ++verified === verifiedByDeadline) {
          elapsed = 4 * 60_000;
          reachedDeadline();
        }
        return response;
      },
    });
    const review: WakeScope = {
      kind: "code_owner_reviews",
      mode: () => "shadow",
      fullFromWaiting: source.fullFromWaiting,
      waiting: (continuation) => source.readWaiting(scope, continuation),
      full: async () => {
        throw new Error("Review reconciliation must use the same scan as the waiting read");
      },
    };
    const result = await runWake({
      now: new Date(now),
      records: [...findings, ...(await ledger.readDays())],
      sources: [review],
      alwaysAsk: [],
      async append(fields) {
        const entry = newEntry(
          JSON.parse(
            JSON.stringify({
              ...fields,
              at: now,
              session: "review-resume",
              actor: "agent:review-resume",
            })
          )
        );
        if (entry.type === "wake") return ledger.append(entry);
        findings.push(entry);
        return entry;
      },
      report: async ({ type }) => {
        notices.push(type);
        return { ownerDelivered: true, errors: [], pending: [] };
      },
    });
    return { result, records: [...findings, ...(await ledger.readDays())], calls: provider.calls };
  }

  try {
    const numbers = Array.from({ length: 100 }, (_, index) => index + 1);
    const first = await wake("2026-01-04T10:06:00Z", numbers, 99);
    expect(first.result.sources.code_owner_reviews).toMatchObject({
      ok: true,
      count: 99,
      partial: { unread: [expect.stringContaining("example/managed#100")] },
    });
    expect(
      first.records
        .filter(({ type }) => type === "found")
        .map(({ item }) => item)
        .sort()
    ).toEqual(numbers.slice(0, 99).map(url).sort());
    expect(first.records.findLast(({ type }) => type === "wake")).toMatchObject({
      full: false,
      full_sources: [],
    });
    expect(first.calls.filter((request) => request === teamSearch)).toHaveLength(1);

    const changed = closeLast ? numbers : [101, ...numbers.slice(1).reverse()];
    const resumed = await wake("2026-01-04T10:11:00Z", changed, 2, closeLast ? 100 : undefined);
    expect(resumed.result.sources.code_owner_reviews).toMatchObject({
      ok: true,
      count: closeLast ? 0 : 2,
    });
    expect(resumed.result.sources.code_owner_reviews).not.toHaveProperty("partial");
    expect(
      resumed.records
        .filter(({ type }) => type === "found")
        .map(({ item }) => item)
        .sort()
    ).toEqual((closeLast ? numbers.slice(0, 99) : [...numbers, 101]).map(url).sort());
    expect(resumed.calls.filter((request) => request.includes("/pulls/")).sort()).toEqual(
      (closeLast ? [100] : [100, 101]).map((number) => `/repos/${repository}/pulls/${number}`)
    );
    expect(resumed.records.findLast(({ type }) => type === "wake")).toMatchObject({
      full: true,
      full_sources: ["code_owner_reviews"],
    });
    expect(notices).not.toContain("source_unreadable");
    if (closeLast) {
      const fresh = await wake("2026-01-04T10:16:00Z", [], 2);
      expect(fresh.result.sources.code_owner_reviews).toMatchObject({ ok: false });
      expect(notices).toContain("source_unreadable");
    }
  } finally {
    rmSync(directory, { recursive: true });
  }
}

test("a fresh wake resumes GitHub review validation after the four-minute deadline", () =>
  reviewDeadlineCase(false));

test("a resumed review scan can reconcile after the last pending pull request closes", () =>
  reviewDeadlineCase(true));

test("a failed pull request read leaves verified reviews available and retries just the unread pull", async () => {
  const second = "https://github.com/example/managed/pull/24";
  const secondPath = `/repos/${repository}/pulls/24`;
  const routes = {
    ...waitingRoutes,
    [teamSearch]: Response.json(
      {
        total_count: 2,
        incomplete_results: false,
        items: [...reviewMatch.items, { number: 24, pull_request: { html_url: second } }],
      },
      { headers: { Date: "Wed, 07 Jan 2026 12:00:00 GMT" } }
    ),
    [secondPath]: new Response(null, { status: 503 }),
  };
  const first = await discovery(routes).source.readWaiting(scope);
  expect(first).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item }],
    partial: { unread: [expect.stringMatching(/example\/managed#24.*HTTP 503/)] },
  });
  if (!first.ok) throw new Error(first.error);
  const { source, calls } = discovery({
    ...routes,
    [secondPath]: Response.json(
      { ...pull, number: 24, html_url: second },
      { headers: { Date: "Thu, 08 Jan 2026 12:00:00 GMT" } }
    ),
    [`/repos/${repository}/issues/24/events?per_page=100`]: teamRequest,
  });
  expect(await source.readWaiting(scope, first.partial?.continuation)).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: second, source_observed_at: "2026-01-07T12:00:00.000Z" }],
  });
  expect(calls.filter((request) => request.includes("/pulls/"))).toEqual([secondPath]);
});

test("a deadline between scoped searches resumes the unread query", async () => {
  const remainingSearch = search("repo:example/repo-3", direct);
  const teamSearches = [repository, "example/repo-2", "example/repo-3"].flatMap((repo) =>
    [direct, teamReviewer].map((reviewer) => search(`repo:${repo}`, reviewer))
  );
  const projectIndex = new Map([
    [repository, "WORK"],
    ["example/repo-2", "WORK"],
    ["example/repo-3", "WORK"],
  ]);
  let elapsed = 0;
  const routes = Object.fromEntries(teamSearches.map((query) => [query, noReviews]));
  const firstProvider = github(routes);
  const first = await createReviewSource({
    projects: async () => projectIndex,
    remainingMs: () => 4 * 60_000 - elapsed,
    read: async (...args) => {
      const response = await firstProvider.read(...args);
      if (firstProvider.calls.length === 4) elapsed = 4 * 60_000;
      return response;
    },
  }).readWaiting(scope);
  expect(first).toMatchObject({
    ok: true,
    count: 0,
    partial: {
      unread: [
        expect.stringContaining("repo:example/repo-3 review-requested:reviewer"),
        expect.stringContaining("repo:example/repo-3 team-review-requested:example/storage"),
      ],
    },
  });
  if (!first.ok) throw new Error(first.error);

  const secondProvider = github(
    Object.fromEntries(teamSearches.slice(4).map((query) => [query, noReviews]))
  );
  const secondSource = createReviewSource({
    projects: async () => projectIndex,
    read: secondProvider.read,
  });
  const resumed = await secondSource.readWaiting(scope, first.partial?.continuation);
  expect(resumed).toMatchObject({ ok: true, count: 0 });
  expect(resumed).not.toHaveProperty("partial");
  expect(secondProvider.calls).toEqual([remainingSearch, teamSearches[5]]);
});

test("an outside team with the same slug does not make a pull request wait on the owner", async () => {
  const { source, calls } = discovery({
    ...waitingRoutes,
    [path]: { ...pull, requested_teams: [{ ...team, organization: { login: "elsewhere" } }] },
  });
  expect(await source.readWaiting(scope)).toEqual({ ok: true, count: 0, items: [] });
  expect(calls).toEqual([directSearch, teamSearch, path]);
});

test("direct and team search matches share one exact pull request read", async () => {
  const { source, calls } = discovery({ ...waitingRoutes, [directSearch]: reviewMatch });
  expect(await source.readWaiting(scope)).toMatchObject({ ok: true, count: 1 });
  expect(calls.filter((request) => request === path)).toHaveLength(1);
});

test("a delivery for an off repository never makes a GitHub request", async () => {
  const { source, calls } = discovery({});
  expect(
    await source.readGitHubEvent(scope, { ...requestEvent, repository: "example/disabled" })
  ).toMatchObject({ item: null });
  expect(
    await source.readGitHubEvent(scope, { ...requestEvent, repository: "elsewhere/managed" })
  ).toMatchObject({ item: null });
  expect(calls).toEqual([]);
});

test("a delivery reads only the named pull request and uses the matching request time", async () => {
  const { source, calls } = discovery({
    [path]: { ...pull, requested_teams: [], requested_reviewers: [{ login: "Reviewer" }] },
    [issueEvents]: [
      {
        event: "review_requested",
        requested_reviewer: { login: "reviewer" },
        created_at: requested,
      },
      {
        event: "review_requested",
        requested_reviewer: { login: "someone-else" },
        created_at: updated,
      },
    ],
  });
  expect<unknown>((await source.readGitHubEvent(scope, requestEvent)).item).toEqual({
    item,
    project: "WORK",
    revision: head,
    arrived: requested,
    source_observed_at: "2026-12-31T12:00:00.000Z",
  });
  expect(calls).toEqual([path, issueEvents]);
});

test("only the durable proxy publication receipt marks a pull request as waiting for the owner", async () => {
  const appPull = { ...pull, user: { login: "review-app[bot]" } };
  const routes = { [path]: appPull, [issueEvents]: teamRequest };
  const { source } = discovery(routes, [receipt]);
  expect<unknown>((await source.readGitHubEvent(scope, requestEvent)).item).toEqual({
    item,
    project: "WORK",
    revision: head,
    arrived: requested,
    source_observed_at: "2026-12-31T12:00:00.000Z",
    ownerWait: true,
  });
  const { source: sharedApp } = discovery(routes, [
    { ...receipt, link: "https://github.com/example/managed/pull/24" },
  ]);
  expect<unknown>((await sharedApp.readGitHubEvent(scope, requestEvent)).item).toEqual({
    item,
    project: "WORK",
    revision: head,
    arrived: requested,
    source_observed_at: "2026-12-31T12:00:00.000Z",
  });
});

test("an own pull request gets owner_wait even when its URL is in always_ask", async () => {
  const wake = reviewWake(waitingRoutes, [receipt], [item]);
  expect((await wake.execute("2026-01-04T10:06:00Z")).work).toEqual([]);
  expect(wake.records.filter((entry) => entry.item === item).map(({ type }) => type)).toEqual([
    "found",
    "owner_wait",
  ]);
});

test("a periodic wake keeps pull request prose out of slotted review work", async () => {
  const wake = reviewWake({
    ...waitingRoutes,
    [teamSearch]: {
      ...reviewMatch,
      items: reviewMatch.items.map((row) => ({ ...row, title: pull.title, body: pull.body })),
    },
  });
  const { work } = await wake.execute("2026-01-04T10:06:00Z");
  expect(work).toHaveLength(1);
  expect(work[0]).toMatchObject({ item, revision: head, slot: 0 });
  expect(work[0]).not.toHaveProperty("title");
  expect(work[0]).not.toHaveProperty("body");
  expect(JSON.stringify(work[0])).not.toContain(pull.title);
  expect(JSON.stringify(work[0])).not.toContain(pull.body);
});

test("an empty review read after a full wake reports unreadable and retains open work", async () => {
  const routes = { ...waitingRoutes };
  const wake = reviewWake(routes);
  const full = await wake.execute("2026-01-04T10:06:00Z");
  expect(full.sources.code_owner_reviews).toMatchObject({
    ok: true,
    count: 1,
    reconcile: { ok: true, count: 1 },
  });
  expect(full.work.map((entry) => entry.item)).toEqual([item]);
  routes[teamSearch] = noReviews;
  const empty = await wake.execute("2026-01-04T10:11:00Z");
  expect(empty.sources.code_owner_reviews).toMatchObject({ ok: false });
  expect(wake.notices).toContain("source_unreadable");
  expect(empty.work.map((entry) => entry.item)).toEqual([item]);
});

test("organization-wide review search excludes off repositories at the server", async () => {
  const boundary = "org:example -repo:example/disabled";
  const ownerSearch = search(boundary, direct);
  const ownersTeamSearch = search(boundary, teamReviewer);
  const { source, calls } = discovery({ [ownerSearch]: noReviews, [ownersTeamSearch]: noReviews });
  expect(
    await source.readWaiting({ config, excludeProjects: ["COLD"], mode: () => "shadow" })
  ).toEqual({
    ok: true,
    count: 0,
    items: [],
  });
  expect(calls).toEqual([ownerSearch, ownersTeamSearch]);
});

test("an incomplete or truncated search reports an unreadable queue", async () => {
  for (const page of [
    { ...noReviews, incomplete_results: true },
    { ...noReviews, total_count: 1_001 },
  ]) {
    const { source, calls } = discovery({ ...waitingRoutes, [teamSearch]: page });
    expect(await source.readWaiting(scope)).toMatchObject({ ok: false });
    expect(calls).toEqual([directSearch, teamSearch]);
  }
});

test("reads every scoped search before confirming there are no reviews", async () => {
  const repositories = Array.from({ length: 201 }, (_, n) => `example/repo-${n}`);
  const routes = Object.fromEntries(
    repositories.flatMap((repo) =>
      [direct, teamReviewer].map((reviewer) => [search(`repo:${repo}`, reviewer), noReviews])
    )
  );
  const { calls, read } = github(routes);
  const source = createReviewSource({
    read,
    projects: async () => new Map(repositories.map((repo) => [repo, "WORK"])),
  });
  expect(await source.readWaiting(scope)).toEqual({ ok: true, count: 0, items: [] });
  expect(calls.sort()).toEqual(Object.keys(routes).sort());
});

async function makePackets(
  files: unknown[],
  detail = pull,
  codeowners = new Response("* @example/storage\n/infra/ @elsewhere/storage\n"),
  mutableFiles = files,
  answer: { user: string; text: string | null; selected?: string[] } = {
    user: "reviewer@example.com",
    text: "Owner decision requires an audit trail",
  }
) {
  const { read } = github({
    [path]: detail,
    [`${path}/files?per_page=100`]: mutableFiles,
    [`/repos/${repository}/compare/${base}...${head}?per_page=1`]: {
      base_commit: { sha: base },
      files,
    },
    [`/repos/${repository}/contents/.github/CODEOWNERS?ref=${base}`]: codeowners,
    [`/repos/${repository}/contents/ARCHITECTURE.md?ref=${base}`]: new Response(
      "## Design principles\n- Record changes with an audit trail.\n"
    ),
    [`/repos/${repository}/contents/src/ARCHITECTURE.md?ref=${base}`]: new Response(
      "## Design principles\n- Keep request filters at the boundary.\n"
    ),
    [`/repos/${repository}/contents/infra/ARCHITECTURE.md?ref=${base}`]: new Response(null, {
      status: 404,
    }),
    [`/repos/${repository}/git/commits/${base}`]: {
      sha: base,
      committer: { date: "2026-01-03T10:00:00Z" },
    },
    [`/repos/${repository}/issues/23/comments?per_page=100`]: [
      { id: 501, body: "Hidden author follow-up", user: { login: "author" } },
      { id: 502, body: "Owner asks for a regression test", user: { login: "reviewer" } },
    ],
    [`${path}/reviews?per_page=100`]: [],
    [`${path}/comments?per_page=100`]: [],
  });
  const directory = await prepareReviewPackets(work, reviewConfig(), {
    read,
    dispatch: async (_config, request) => {
      expect(request).toBe(`/api/v1/asks/${decisionId}`);
      return {
        ask: {
          id: decisionId,
          issue_key: "WORK-5",
          question: "Hidden Dispatch recommendation",
          options: [],
          answer,
        },
      };
    },
  });
  try {
    return {
      facts: await readFile(join(directory, "facts.json"), "utf8"),
      argument: await readFile(join(directory, "argument.json"), "utf8"),
    };
  } finally {
    await rm(directory, { recursive: true });
  }
}

test("facts preserve the complete hold diff and limit merits to base CODEOWNERS", async () => {
  const packet = await makePackets([owned, outside]);
  const { item: binding, facts, withheld } = JSON.parse(packet.facts);
  expect(binding).toMatchObject({ issue: "WORK-5", revision: head });
  expect(facts.cannotRead).toBeUndefined();
  expect(facts.architecture).toMatchObject([
    { path: "ARCHITECTURE.md", revision: base },
    { path: "src/ARCHITECTURE.md", revision: base },
  ]);
  expect(facts.fullDiff.map(({ filename, patch }: typeof owned) => [filename, patch])).toEqual([
    ["src/api.ts", "@@ -1 +1 @@\n-old code\n+new code"],
    ["infra/credentials.ts", "@@ -0,0 +1 @@\n+revokeCredential()"],
  ]);
  expect(facts.ownerDiff.map(({ filename }: typeof owned) => filename)).toEqual(["src/api.ts"]);
  expect(packet.facts).toContain(`dispatch://WORK-5/ask/${decisionId}`);
  expect(packet.facts).toContain("Owner decision requires an audit trail");
  expect(packet.facts).toContain("Owner asks for a regression test");
  expect(packet.facts).not.toContain("Hidden ");
  expect(withheld).toEqual(
    expect.arrayContaining([
      { source: item, id: "23", field: "title" },
      { source: item, id: "23", field: "body" },
      { source: `${item}#issuecomment-501`, id: "501", field: "body" },
    ])
  );
  expect(packet.argument).toContain("Hidden title recommendation");
  expect(packet.argument).toContain("Hidden body recommendation");
  expect(packet.argument).toContain("Hidden author follow-up");
});

test("the judged diff remains at the bound head when the numbered pull request diff changes", async () => {
  const otherHeadFile = { ...owned, patch: "@@ -1 +1 @@\n-old code\n+different revision" };
  const packet = await makePackets([owned, outside], pull, undefined, [otherHeadFile, outside]);
  const { facts } = JSON.parse(packet.facts);
  expect(facts.cannotRead).toBeUndefined();
  expect(facts.ownerDiff[0].patch).toContain("+new code");
  expect(packet.facts).not.toContain("+different revision");
});

test("the owner's selected option is evidence when the linked Dispatch answer has no text", async () => {
  const packet = await makePackets([owned, outside], pull, undefined, undefined, {
    user: "reviewer@example.com",
    text: null,
    selected: ["Keep the audit trail"],
  });
  const { facts } = JSON.parse(packet.facts);
  expect(facts.evidence).toContainEqual({
    link: `dispatch://WORK-5/ask/${decisionId}`,
    text: "Keep the audit trail",
  });
  expect(packet.facts).not.toContain("Hidden Dispatch recommendation");
  expect(packet.argument).toContain("Hidden Dispatch recommendation");
});

test("an unreadable CODEOWNERS file still exposes the complete diff for mandatory holds", async () => {
  const packet = await makePackets([owned, outside], pull, new Response(null, { status: 500 }));
  const { facts } = JSON.parse(packet.facts);
  expect(facts.cannotRead).toMatch(/CODEOWNERS/);
  expect(facts.fullDiff).toContainEqual(
    expect.objectContaining({
      filename: "infra/credentials.ts",
      patch: expect.stringContaining("+revokeCredential()"),
    })
  );
  expect(facts.ownerDiff).toBeUndefined();
});

test("a missing non-owner file makes the mandatory-hold diff unreadable", async () => {
  const { facts } = JSON.parse((await makePackets([owned])).facts);
  expect(facts.cannotRead).toMatch(/diff/i);
});

test("matching file totals do not make a truncated patch readable", async () => {
  const { facts } = JSON.parse(
    (await makePackets([owned, { ...outside, patch: "@@ -0,0 +1 @@" }])).facts
  );
  expect(facts.cannotRead).toMatch(/diff/i);
});
