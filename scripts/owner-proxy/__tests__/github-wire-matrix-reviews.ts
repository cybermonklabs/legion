import {
  addPagePair,
  type Case,
  type DriverOptions,
  fixtureTime,
  malformedEntry,
  owner,
  type Profile,
  type Reply,
  requiredReply,
  reviewArrival,
} from "./github-wire-matrix-cases.ts";

const repo = "example/managed";
const secondary = "example/sibling";
const root = `/repos/${repo}`;
const head = "a".repeat(40);
const base = "b".repeat(40);
const team = { slug: "reviewers", organization: { login: "example" } };
const pull = `${root}/pulls/24`;
const history = `${root}/issues/24/events?per_page=100`;
const comparison = `${root}/compare/${base}...${head}?per_page=1`;
const commit = `${root}/git/commits/${base}`;
const listing = "/orgs/example/repos?type=all&per_page=100";
const searchOnly =
  "A named delivery reads only its numbered pull request and request history, with no review search.";
const listOnly =
  "A named delivery takes the repository from the event and never enumerates the organization.";
const ownerFiles = [".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"] as const;

export const namedReview = {
  repository: repo,
  number: 24,
  at: reviewArrival,
  action: "review_requested",
};

function reviewItem(repository: string, number: number) {
  return `https://github.com/${repository}/pull/${number}`;
}

function match(repository: string, number: number) {
  return { number, pull_request: { html_url: reviewItem(repository, number) } };
}

function search(qualifier: string, teamQuery = false) {
  const reviewer = teamQuery
    ? "team-review-requested:example/reviewers"
    : `review-requested:${owner}`;
  return `/search/issues?${new URLSearchParams({ q: `is:pr is:open ${qualifier} ${reviewer}`, per_page: "100" })}`;
}

function results(items: unknown[], total = items.length) {
  return { total_count: total, incomplete_results: false, items };
}

function reviewFixture(
  repository: string,
  number: number,
  ownerFile = ownerFiles[0] as string,
  teamReview = false
) {
  const repoRoot = `/repos/${repository}`;
  const pullPath = `${repoRoot}/pulls/${number}`;
  const eventPath = `${repoRoot}/issues/${number}/events?per_page=100`;
  const response: Map<string, Reply> = new Map([
    [
      pullPath,
      {
        json: {
          number,
          html_url: reviewItem(repository, number),
          state: "open",
          merged: false,
          head: { sha: head },
          base: { sha: base },
          requested_reviewers: teamReview ? [] : [{ login: owner }],
          requested_teams: teamReview ? [team] : [],
          user: { login: "author" },
          changed_files: 1,
          additions: 1,
          deletions: 0,
        },
      },
    ],
    [
      `${repoRoot}/compare/${base}...${head}?per_page=1`,
      {
        json: {
          base_commit: { sha: base },
          files: [
            {
              filename: "src/app.ts",
              status: "added",
              additions: 1,
              deletions: 0,
              changes: 1,
              patch: "@@ -0,0 +1 @@\n+service",
            },
          ],
        },
      },
    ],
    [
      `${repoRoot}/contents/ARCHITECTURE.md?ref=${base}`,
      { body: "# Repository principles\n- Prefer complete evidence.\n" },
    ],
    [
      `${repoRoot}/contents/src/ARCHITECTURE.md?ref=${base}`,
      { body: "# Component principles\n- Use the reviewed change.\n" },
    ],
    [
      `${repoRoot}/git/commits/${base}`,
      { json: { sha: base, committer: { date: reviewArrival } } },
    ],
  ]);
  for (const file of ownerFiles) {
    response.set(
      `${repoRoot}/contents/${file}?ref=${base}`,
      file === ownerFile ? { body: `* @${owner}\n` } : { status: 404 }
    );
  }
  const requested = teamReview
    ? { requested_team: team }
    : { requested_reviewer: { login: owner } };
  addPagePair(
    response,
    eventPath,
    [{ event: "labeled" }],
    [{ event: "review_requested", created_at: reviewArrival, ...requested }]
  );
  for (const endpoint of [
    `${repoRoot}/issues/${number}/comments`,
    `${pullPath}/reviews`,
    `${pullPath}/comments`,
  ]) {
    const rows = [1, 2].map((id) => ({
      id,
      user: { login: owner },
      body: `Read page ${id}.`,
      state: "COMMENTED",
      submitted_at: reviewArrival,
      created_at: reviewArrival,
      updated_at: reviewArrival,
      path: "src/app.ts",
      html_url: `${reviewItem(repository, number)}#fixture-comment-${id}`,
      pull_request_review_id: id,
    }));
    addPagePair(response, `${endpoint}?per_page=100`, [rows[0]], [rows[1]]);
  }
  return response;
}

function reviewProfile(ownerFile?: string): Omit<Profile, "malformed"> {
  return {
    options: {
      now: fixtureTime,
      github: { orgs: ["example"], teams: [] },
      kinds: { code_owner_reviews: "shadow" },
    },
    responses: new Map([
      ...reviewFixture(repo, 24, ownerFile),
      ...reviewFixture(secondary, 23),
      [search("org:example"), { json: results([match(secondary, 23), match(repo, 24)]) }],
    ]),
    kind: "code_owner_reviews",
    item: reviewItem(repo, 24),
    recoveredArrival: reviewArrival,
    sibling: reviewItem(secondary, 23),
    delivery: namedReview,
    siblingDelivery: { ...namedReview, repository: secondary, number: 23 },
  };
}

const discovery: Case[] = [
  {
    name: "numbered pull request",
    url: pull,
    named: true,
    stage: "discovery",
    profile: () => ({
      ...reviewProfile(),
      malformed: { json: null },
      absentWhenUnread: true,
    }),
  },
  ...[history, `${history}&page=2`].map(
    (url): Case => ({
      name: "review request history",
      url,
      named: true,
      stage: "discovery",
      profile() {
        const profile = reviewProfile();
        return {
          ...profile,
          malformed: malformedEntry(requiredReply(profile.responses, url)),
        };
      },
    })
  ),
];

for (const [scope, teamQuery, later] of [
  ["repository", false, false],
  ["repository", false, true],
  ["repository", true, false],
  ["repository", true, true],
  ["org", false, false],
  ["org", false, true],
  ["org", true, false],
  ["org", true, true],
  ["excluded", false, false],
  ["excluded", false, true],
  ["excluded", true, false],
  ["excluded", true, true],
] as const) {
  const qualifier =
    scope === "repository"
      ? `repo:${repo}`
      : scope === "excluded"
        ? "org:example -repo:example/excluded"
        : "org:example";
  const first = search(qualifier, teamQuery);
  const url = later ? `${first}&page=2` : first;
  discovery.push({
    name: `${scope} ${teamQuery ? "team" : "reviewer"} search`,
    url,
    named: searchOnly,
    stage: "discovery",
    profile() {
      const { responses, ...profile } = reviewProfile();
      const github = { orgs: ["example"], teams: teamQuery ? ["example/reviewers"] : [] };
      const options: Omit<DriverOptions, "routes"> = { ...profile.options, github };
      if (scope === "repository") {
        options.kinds = { code_owner_reviews: "off" };
        options.projects = {
          WIRE: { kinds: { code_owner_reviews: "shadow" } },
          SIBLING: { kinds: { code_owner_reviews: "shadow" } },
        };
        options.projectRepositories = { WIRE: repo, SIBLING: secondary };
        responses.set(search(`repo:${secondary}`), { json: results([match(secondary, 23)]) });
        if (teamQuery) responses.set(search(`repo:${secondary}`, true), { json: results([]) });
      } else if (scope === "excluded") {
        options.projects = { OFF: { kinds: { code_owner_reviews: "off" } } };
        options.projectRepositories = { OFF: "example/excluded" };
      }
      if (teamQuery) {
        for (const [path, reply] of reviewFixture(repo, 24, undefined, true))
          responses.set(path, reply);
        responses.set(search(qualifier), {
          json: results(scope === "repository" ? [] : [match(secondary, 23)]),
        });
      }
      responses.set(`${root}/pulls/25`, {
        json: {
          number: 25,
          html_url: reviewItem(repo, 25),
          head: { sha: head },
          base: { sha: base },
          state: "closed",
        },
      });
      const good = match(repo, 24);
      const spare = match(repo, 25);
      const siblingInSearch = scope !== "repository" && !teamQuery ? [match(secondary, 23)] : [];
      if (later) {
        const previous = match(repo, 26);
        responses.set(`${root}/pulls/26`, {
          json: {
            number: 26,
            html_url: reviewItem(repo, 26),
            head: { sha: head },
            base: { sha: base },
            state: "closed",
          },
        });
        const total = siblingInSearch.length + 3;
        addPagePair(
          responses,
          first,
          results([...siblingInSearch, previous], total),
          results([spare, good], total)
        );
      } else responses.set(first, { json: results([...siblingInSearch, spare, good]) });
      return {
        ...profile,
        options,
        responses,
        malformed: {
          json: later
            ? results([null, good], siblingInSearch.length + 3)
            : results([...siblingInSearch, null, good]),
        },
        failureScope: "request",
        absentWhenUnread: true,
        malformedSiblingQueued: true,
      };
    },
  });
}

for (const url of [listing, `${listing}&page=2`]) {
  discovery.push({
    name: "organization repository listing",
    url,
    named: listOnly,
    stage: "discovery",
    profile() {
      const { options, responses, ...profile } = reviewProfile();
      const exclusions = Array.from(
        { length: 6 },
        (_, number) => [`OFF${number}`, `example/excluded-${number}`] as const
      );
      const projects = Object.fromEntries(
        exclusions.map(([key]) => [key, { kinds: { code_owner_reviews: "off" as const } }])
      );
      const projectRepositories = { ...Object.fromEntries(exclusions), HEALTHY: secondary };
      const row = { full_name: repo };
      const healthy = { full_name: secondary };
      if (url === listing) responses.set(listing, { json: [row, healthy] });
      else addPagePair(responses, listing, [healthy], [row]);
      responses.set(search(`repo:${secondary}`), { json: results([match(secondary, 23)]) });
      responses.set(search(`repo:${repo}`), { json: results([match(repo, 24)]) });
      return {
        ...profile,
        options: { ...options, projects, projectRepositories },
        responses,
        malformed: malformedEntry(requiredReply(responses, url)),
        failureScope: "request",
        absentWhenUnread: true,
        malformedSiblingQueued: true,
      };
    },
  });
}

const packetReads: readonly (readonly [string, string, Reply | undefined])[] = [
  ["identity during a review packet", "/user", { json: { login: null } }],
  ["review diff", comparison, undefined],
  ["review architecture revision", commit, { json: { sha: base } }],
  ...ownerFiles.map(
    (file) =>
      [
        `review ${file}`,
        `${root}/contents/${file}?ref=${base}`,
        { body: Uint8Array.of(255) },
      ] as const
  ),
  ...["ARCHITECTURE.md", "src/ARCHITECTURE.md"].map(
    (file) =>
      [
        `review ${file}`,
        `${root}/contents/${file}?ref=${base}`,
        { body: Uint8Array.of(255) },
      ] as const
  ),
];
const packet: Case[] = packetReads.map(([name, url, malformed]) => ({
  name,
  url,
  stage: "packet",
  named: true,
  profile() {
    const profile = reviewProfile(ownerFiles.find((file) => url.includes(`/contents/${file}?`)));
    if (url === "/user") profile.responses.set("/user", { json: { login: owner } });
    return {
      ...profile,
      malformed: malformed ?? malformedEntry(requiredReply(profile.responses, comparison), "files"),
    };
  },
}));

for (const endpoint of [`${root}/issues/24/comments`, `${pull}/reviews`, `${pull}/comments`]) {
  for (const suffix of ["?per_page=100", "?per_page=100&page=2"]) {
    const url = `${endpoint}${suffix}`;
    packet.push({
      name: "review discussion",
      url,
      stage: "packet",
      named: true,
      profile() {
        const profile = reviewProfile();
        return {
          ...profile,
          malformed: malformedEntry(requiredReply(profile.responses, url)),
        };
      },
    });
  }
}

export const reviewCases = [...discovery, ...packet];
