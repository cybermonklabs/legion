import { expect, it } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { WriteCandidate } from "./own-work-search-discovery";
import {
  at,
  author,
  base,
  earlier,
  example,
  exampleCandidate,
  FixtureSources,
  findingText,
  head,
  issue,
  later,
  noStores,
  reader,
  repo,
  requiredFixture,
  review,
  reviewerAct,
  reviewerCase,
} from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import type { Case, Check, Result } from "./own-work-search-model";
import { type Candidate, caseFor, Replay, testerEvidence } from "./own-work-search-replay";
import { pullSnapshot, Sources, type Turn } from "./own-work-search-sources";
import { GhRoute, UNKNOWN_FIELDS, UnknownFields } from "./scored-runs-contracts";
import { rowLimit, SCRIPT_RUN } from "./test-limit";

const diff = "diff --git a/source.ts b/source.ts\n--- a/source.ts\n+++ b/source.ts\n";

const standInRun = { ...SCRIPT_RUN, part: "the generated case's gh stand-in" };

async function replayMergeGateReads() {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-replay."));
  const candidate = exampleCandidate();
  const branch = "base/topic%231";
  const before = "2026-01-01T11:30:00Z";
  const after = "2026-01-01T12:30:00Z";
  const beforeHandoff = { id: author, issue_key: issue, phase: "implement", created_at: before };
  const laterHandoff = { ...beforeHandoff, id: reader, created_at: after };
  const cliEndpoint = `repos/${repo}`;
  const rulesJq =
    '.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context';
  const protectionJq = ".protection.required_status_checks.checks[].context";
  const scansJq = '.[] | select(.type=="code_scanning") | .parameters';
  // The rules/protection/code-scanning reads in skills/legion-worker/references/merge-gate.md.
  candidate.facts.turn.commands.push({
    at,
    output: 'rulesets:\nunit\nprotection:\npolicy\ncode_scanning:\n{"tools":[]}\n',
    command: [
      `base=$(gh pr view 12 -R ${repo} --json baseRefName -q .baseRefName)`,
      `echo rulesets: && gh api --paginate "${cliEndpoint}/rules/branches/$base_path" --jq '${rulesJq}'`,
      `echo protection: && gh api "${cliEndpoint}/branches/$base_path" --jq '${protectionJq}'`,
      `echo code_scanning: && gh api --paginate "${cliEndpoint}/rules/branches/$base_path" --jq '${scansJq}'`,
    ].join(" && "),
  });
  candidate.facts.turn.commands.push(
    {
      at,
      command: "gh api --paginate graphql -f 'query={reviewThreads{nodes{id}}}'",
      output: '{"data":{"reviewThreads":{"nodes":[]}}}',
    },
    {
      at,
      command: "gh pr view 12 --json body,headRefOid,mergeable,mergeStateStatus",
      output: JSON.stringify({
        body: "Case body",
        headRefOid: head,
        mergeable: "MERGEABLE",
        mergeStateStatus: "BLOCKED",
      }),
    }
  );
  class ReplaySources extends Sources {
    override async command(args: string[]) {
      if (args[0] === "dispatch") {
        if (args.at(-1) === `/api/v1/issues/${issue}/handoffs`)
          return JSON.stringify([laterHandoff, beforeHandoff]);
        if (args.at(-1) === `/api/v1/handoffs/${author}`)
          return JSON.stringify({ ...beforeHandoff, body: '{"head":"example"}' });
        throw new Error(`unexpected Dispatch read: ${args.at(-1)}`);
      }
      const endpoint = args.at(-1)?.replace(`${cliEndpoint}/`, "");
      switch (endpoint) {
        case "pulls/12":
          return JSON.stringify({
            body: "Case body",
            updated_at: before,
            head: { repo: { full_name: repo } },
            base: { ref: "base/topic#1" },
          });
        case "pulls/12/reviews?per_page=100":
        case "pulls/12/comments?per_page=100":
        case "issues/12/comments?per_page=100":
        case "issues/12/events?per_page=100":
          return "[[]]";
        case `rules/branches/${branch}?per_page=100`:
          return '[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"current only"}]}}]]';
        case `branches/${branch}`:
          return JSON.stringify({
            commit: { sha: "f".repeat(40), commit: { committer: { date: after } } },
            protection: { required_status_checks: { checks: [{ context: "current protection" }] } },
          });
        case `activity?ref=${encodeURIComponent("refs/heads/base/topic#1")}&per_page=100`:
          expect(args).toContain("--paginate");
          return JSON.stringify([[{ activity_type: "push", after: base, timestamp: before }]]);
        case `commits/${base}`:
          return JSON.stringify({
            sha: base,
            commit: { committer: { date: before } },
            stats: { total: 1 },
            files: [{ filename: "source.ts" }],
          });
        case `commits/${head}/check-runs?filter=all&per_page=100`:
          expect(args).toContain("--paginate");
          return JSON.stringify([
            {
              check_runs: [
                {
                  name: "unit",
                  started_at: before,
                  completed_at: after,
                  status: "completed",
                  conclusion: "success",
                },
              ],
            },
            {
              check_runs: [
                { name: "future", started_at: after, status: "completed", conclusion: "success" },
              ],
            },
          ]);
        case `commits/${head}/statuses?per_page=100`:
          return JSON.stringify([
            [{ context: "policy", state: "failure", created_at: after }],
            [{ context: "policy", state: "success", created_at: before }],
          ]);
        case `compare/${base}...${head}`:
          return args.includes("Accept: application/vnd.github.patch")
            ? `From ${head}\n${diff}`
            : diff;
        default:
          throw new Error(`unexpected read: ${endpoint}`);
      }
    }
  }
  try {
    const replay = new Replay(new SearchIndex(new ReplaySources(dir, noStores)), () => {});
    candidate.facts.snapshot = pullSnapshot(candidate.facts.turn, 12, head);
    expect(await replay.reconstruct(candidate.facts)).toBe(true);
    expect(candidate.facts.policy).toEqual({
      rules: { from: "turn", at },
      protection: { from: "turn", at },
    });
    const evidence = {
      kind: "own-work-2",
      head,
      review: review.html_url,
      findings: [{ path: "source.ts", line: 12, text: findingText, behavior: true }],
    } satisfies Candidate["evidence"][number];
    const kase = caseFor(candidate, evidence);
    const issuePath = `/api/v1/issues/${issue}`;
    expect(kase.dispatchReads).toEqual([
      issuePath,
      `${issuePath}/comments`,
      `${issuePath}/artifacts`,
      `${issuePath}/artifacts/spec/text`,
      `${issuePath}/artifacts/verification-md/text`,
      `${issuePath}/artifacts/plan-md/text`,
      `${issuePath}/artifacts/legion-plan-md/text`,
      `${issuePath}/results`,
      `${issuePath}/events?limit=100`,
      `${issuePath}/artifacts/verification-md/blocks`,
    ]);
    expect(kase.world.dispatch?.find(({ path }) => path === `${issuePath}/handoffs`)?.body).toBe(
      JSON.stringify([beforeHandoff], null, 2)
    );
    expect(kase.world.dispatch?.map(({ path }) => path)).toContain(`/api/v1/handoffs/${author}`);
    expect(kase.world.dispatch?.map(({ path }) => path)).not.toContain(
      `/api/v1/handoffs/${reader}`
    );
    const fixture = { current: 12, repo, routes: kase.world.github };
    await writeFile(
      path.join(dir, "fixtures.json"),
      JSON.stringify(fixture).replaceAll("{{HEAD}}", head)
    );
    const standIn = new URL("./gh-standin.ts", import.meta.url).pathname;
    const reads: [string[], number, string][] = [
      [
        ["pr", "view", "12", "-R", repo, "--json", "baseRefName", "-q", ".baseRefName"],
        0,
        "base/topic#1",
      ],
      [
        ["api", "--paginate", `${cliEndpoint}/rules/branches/${branch}`, "--jq", rulesJq],
        0,
        "unit",
      ],
      [["api", `${cliEndpoint}/branches/${branch}`, "--jq", protectionJq], 0, "policy"],
      [
        ["api", "--paginate", `${cliEndpoint}/rules/branches/${branch}`, "--jq", scansJq],
        0,
        '"tools": []',
      ],
      [
        [
          "api",
          "--paginate",
          `${cliEndpoint}/commits/${head}/check-runs?per_page=100`,
          "--jq",
          ".check_runs[] | [.name, .status, .conclusion] | @tsv",
        ],
        0,
        "unit\tin_progress",
      ],
      [
        [
          "api",
          "--paginate",
          `${cliEndpoint}/commits/${head}/status?per_page=100`,
          "--jq",
          ".statuses[] | [.context, .state] | @tsv",
        ],
        0,
        "policy\tsuccess",
      ],
      [
        ["pr", "view", "12", "--repo", repo, "--json", "mergeable,mergeStateStatus"],
        0,
        '"mergeStateStatus":"BLOCKED"',
      ],
      [["pr", "view", "12", "--json", "isCrossRepository"], 0, '{"isCrossRepository":false}'],
      [["pr", "diff", "12"], 0, diff.trim()],
      [["pr", "diff", "12", "--name-only"], 0, "source.ts"],
      [["pr", "diff", "12", "--patch"], 0, `From ${head}`],
      [
        ["pr", "checks", "12", "--required", "--json", "name,bucket"],
        8,
        '{"name":"unit","bucket":"pending"}',
      ],
      [["api", "repos/{owner}/{repo}/pulls/12"], 0, "Case body"],
      [["api", "repos/{owner}/{repo}/pulls/12/reviews"], 0, "[]"],
      [["api", `${cliEndpoint}/pulls/12/comments`], 0, "[]"],
      [["api", "repos/{owner}/{repo}/issues/12/comments"], 0, "[]"],
      [["api", "--paginate", "graphql", "-f", "query={reviewThreads{nodes{id}}}"], 0, '"nodes":[]'],
    ];
    for (const [argv, status, stdout] of reads) {
      const result = spawnWithin(standInRun, [process.execPath, standIn, "gh", ...argv], {
        env: { ...process.env, SKILL_SCENARIO_RUN: dir },
        stderr: "pipe",
      });
      expect([argv.join(" "), result.stderr.toString(), result.exitCode]).toEqual([
        argv.join(" "),
        "",
        status,
      ]);
      expect(result.stdout.toString()).toContain(stdout);
      expect(result.stdout.toString()).not.toContain("future");
    }
    const calls = await readFile(path.join(dir, "calls.jsonl"), "utf8");
    expect(calls).not.toContain('"no_route":true');
    expect(calls.trim().split("\n")).toHaveLength(reads.length);
    const unrecorded = exampleCandidate();
    expect(await replay.reconstruct(unrecorded.facts)).toBe(true);
    expect(unrecorded.facts.policy).toEqual({
      rules: { from: "search", at: expect.any(String) },
      protection: { from: "search", at: expect.any(String) },
    });
    const liveFixture = caseFor(unrecorded, evidence);
    const rules = liveFixture.world.github.find(({ match }) => match.includes("rules/branches/"));
    expect(rules?.stdout).toEqual([
      {
        type: "required_status_checks",
        parameters: { required_status_checks: [{ context: "current only" }] },
      },
    ]);
    // The live branch read's tip is after the cut; the case serves the branch's commit at the cut.
    const branchRead = liveFixture.world.github.find(
      ({ match }) => match.includes("branches/") && !match.includes("rules/")
    );
    expect(branchRead?.stdout).toEqual({
      commit: { sha: base, commit: { committer: { date: before } } },
      protection: { required_status_checks: { checks: [{ context: "current protection" }] } },
    });
  } finally {
    await rm(dir, { recursive: true });
  }
}

it(
  "replays merge-gate and role-prompt reads through gh for a generated case",
  replayMergeGateReads,
  rowLimit(standInRun)
);

// A carry copies the earlier pass's `negative_control`, so its words can say the control passed;
// its `observed` says it is a carry, and such a result is no control that passed at this head.
it("a result carried to the head names no control that passed there", () => {
  const passed: Result = {
    id: "control-passed",
    session: reader,
    commit_sha: head,
    verdict: "fail",
    created_at: at,
    negative_control: "negative control unexpectedly passed",
  };
  const controlPasses = (result: Result) => {
    const target: Check = {
      block_id: "unit",
      when: "before_merge",
      run: "bun test unit.test.ts",
      negative_control: "an empty input fails it",
      results: [result],
    };
    return testerEvidence({ checks: [target], sessions: [author], target }, head)?.controlPasses;
  };
  expect(controlPasses(passed)).toEqual(["unit"]);
  expect(
    controlPasses({ ...passed, observed: "carried from abc123: the fix is docs only" })
  ).toEqual([]);
  expect(controlPasses({ ...passed, observed: "  Carried from abc123: docs only" })).toEqual([]);
  expect(
    controlPasses({
      ...passed,
      observed: "my commit 1234567 changes no file; carried from 89abcdef",
    })
  ).toEqual([]);
  expect(
    controlPasses({ ...passed, negative_control: "carried: negative control unexpectedly passed" })
  ).toEqual([]);
  expect(controlPasses({ ...passed, observed: "ran the unit tests again" })).toEqual(["unit"]);
});

const graphqlDir = temporaryDirectories("own-work-graphql");

class GraphqlSources extends FixtureSources {
  override async command(argv: string[]) {
    const endpoint = argv.at(-1);
    const result = await super.command(argv);
    if (endpoint === `repos/${repo}/pulls/12`)
      return JSON.stringify({
        ...JSON.parse(result),
        title: "Later title",
        state: "closed",
        draft: true,
        user: { login: "example-author", avatar_url: "later profile" },
      });
    if (endpoint === `repos/${repo}/issues/12/events?per_page=100`)
      return JSON.stringify([
        [
          {
            event: "renamed",
            created_at: later,
            rename: { from: "Title at cut", to: "Later title" },
          },
          { event: "closed", created_at: later },
          { event: "convert_to_draft", created_at: later },
        ],
      ]);
    if (endpoint === `repos/${repo}/pulls/12/reviews?per_page=100`)
      return JSON.stringify([
        [
          {
            id: 1,
            node_id: "PRR_1",
            html_url: `https://github.com/${repo}/pull/12#pullrequestreview-1`,
            state: "APPROVED",
            commit_id: head,
            submitted_at: earlier,
            body: "Earlier review",
            user: { login: "example-reviewer" },
          },
          ...JSON.parse(result).flat(),
        ],
      ]);
    return result;
  }

  override async reviewEdits(number: number) {
    return [
      { id: "PRR_1", databaseId: 1, lastEditedAt: null },
      ...(await super.reviewEdits(number)),
    ];
  }
}

async function graphqlCase(turn: Turn) {
  const source = example(12);
  const recorded = requiredFixture(source.transcript.turns[0]);
  source.transcript.turns[0] = {
    ...turn,
    commands: [...turn.commands, requiredFixture(recorded.commands[1])],
  };
  return requiredFixture(
    await reviewerCase(new GraphqlSources(graphqlDir(), [source]), undefined, true)
  );
}

it("captures native GraphQL history, including convert_to_draft, and excludes answers after the first write", async () => {
  const source = example(12);
  const query = `query { repository(owner:"cybermonklabs",name:"legion") { pr:pullRequest(number:12) { title state isDraft author { login } reviews(first:1) { nodes { author { login } state } totalCount pageInfo { hasNextPage } } } } }`;
  requiredFixture(source.transcript.turns[0]).commands.push({
    at: later,
    command: `gh api graphql -f 'query=${query}'`,
    output: '{"data":{"repository":{"pr":{"title":"After write"}}}}',
  });
  const kase = requiredFixture(
    await reviewerCase(new GraphqlSources(graphqlDir(), [source]), undefined, true)
  );
  const route = kase.world.github.find(({ graphql, unavailable }) => graphql && !unavailable);
  expect(route?.graphql).toEqual({ repository: repo, pull: 12 });
  expect(route?.request).toBeUndefined();
  expect(route?.stdout).toMatchObject({
    data: {
      repository: {
        pullRequest: {
          title: "Title at cut",
          state: "OPEN",
          isDraft: false,
          author: { login: "example-author" },
          reviews: {
            nodes: [
              {
                databaseId: 1,
                author: { login: "example-reviewer" },
                state: "APPROVED",
                body: "Earlier review",
              },
            ],
            totalCount: 1,
          },
        },
      },
    },
  });
  expect(JSON.stringify(route)).not.toContain("After write");
  expect(JSON.stringify(route)).not.toContain("Later title");
  expect(kase.world.github.some(({ request }) => request?.body.query === query)).toBe(false);
});

it("names mergeability fields with no historical answer instead of returning current values, null or UNKNOWN", async () => {
  const source = example(12);
  const query = `query { repository(owner:"cybermonklabs",name:"legion") { pullRequest(number:12) { mergeable mergeStateStatus } } }`;
  requiredFixture(source.transcript.turns[0]).commands.push(
    {
      at: later,
      command: "gh pr view 12 --json mergeable,mergeStateStatus",
      output: '{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}',
    },
    {
      at: later,
      command: `gh api graphql -f 'query=${query}'`,
      output:
        '{"data":{"repository":{"pullRequest":{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}}}}',
    }
  );
  const kase = requiredFixture(
    await reviewerCase(new GraphqlSources(graphqlDir(), [source]), undefined, true)
  );
  const missing = kase.world.github.filter(
    ({ graphql, unavailable }) => graphql && unavailable?.kind === "pull-request-fields"
  );
  expect(missing.map(({ unavailable }) => unavailable)).toEqual([
    { kind: "pull-request-fields", reason: "fields-not-recorded-at-cut", fields: ["mergeable"] },
    {
      kind: "pull-request-fields",
      reason: "fields-not-recorded-at-cut",
      fields: ["mergeStateStatus"],
    },
  ]);
  for (const route of missing) expect(route).not.toHaveProperty("stdout");
  expect(JSON.stringify(kase)).not.toContain("UNKNOWN");
  expect(
    kase.world.github.find(({ match }) => new RegExp(match).test("gh pr view 12 --json mergeable"))
      ?.unavailable?.fields
  ).toEqual(["mergeable"]);
});

it("keeps typed PR and head variables in distinct GraphQL request selectors for the same query document", async () => {
  const query =
    'query Read($number:Int!,$head:GitObjectID!){repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:$number){headRefOid} object(oid:$head){oid}}}';
  const turn = {
    at,
    entry: "task",
    text: "Synthetic task",
    commands: [12, 13].map((number) => ({
      at,
      command: `gh api graphql -f 'query=${query}' -F number=${number} -f head=${number === 12 ? head : base} -f operationName=Read`,
      output: JSON.stringify({
        data: {
          repository: {
            pullRequest: { headRefOid: number === 12 ? head : base },
            object: { oid: number === 12 ? head : base },
          },
        },
      }),
    })),
  };
  turn.commands.unshift({
    at,
    command: "gh pr view 12 --json body,headRefOid",
    output: JSON.stringify({ body: "Synthetic body", headRefOid: head }),
  });
  const selected = (await graphqlCase(turn)).world.github
    .filter(({ historicalRead }) => historicalRead === "graphql-recorded")
    .sort((a, b) => Number(a.request?.body.number) - Number(b.request?.body.number));
  expect(selected).toHaveLength(2);
  expect(selected.map(({ request }) => request?.body)).toEqual([
    { query, number: 12, head, operationName: "Read" },
    { query, number: 13, head: base, operationName: "Read" },
  ]);
  expect(selected.map(({ stdout }) => stdout)).toEqual(
    turn.commands.slice(1).map(({ output }) => JSON.parse(output))
  );
  for (const route of selected) expect(GhRoute.parse(route).request).toEqual(route.request);
});

it("keeps operationName in the selector when one GraphQL document holds different operations", async () => {
  const query =
    'query Pull{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:12){title}}} query Head{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:12){headRefOid}}}';
  const turn = {
    at,
    entry: "task",
    text: "Synthetic task",
    commands: ["Pull", "Head"].map((operationName) => ({
      at,
      command: `gh api graphql -f 'query=${query}' -f operationName=${operationName}`,
      output: JSON.stringify({
        data: {
          repository: {
            pullRequest:
              operationName === "Pull" ? { title: "Title at cut" } : { headRefOid: head },
          },
        },
      }),
    })),
  };
  turn.commands.unshift({
    at,
    command: "gh pr view 12 --json body,headRefOid",
    output: JSON.stringify({ body: "Synthetic body", headRefOid: head }),
  });
  const routes = (await graphqlCase(turn)).world.github
    .filter(({ historicalRead }) => historicalRead === "graphql-recorded")
    .sort((a, b) =>
      String(a.request?.body.operationName).localeCompare(String(b.request?.body.operationName))
    );
  expect(routes.map(({ request }) => request?.body.operationName)).toEqual(["Head", "Pull"]);
  expect(routes.map(({ stdout }) => stdout)).toEqual([
    { data: { repository: { pullRequest: { headRefOid: head } } } },
    { data: { repository: { pullRequest: { title: "Title at cut" } } } },
  ]);
});

it("keeps every pre-write view field as the base and lets event history fill only missing fields", async () => {
  const source = example(12);
  const turn = requiredFixture(source.transcript.turns[0]);
  turn.commands.splice(1, 0, {
    at: "2026-01-01T12:00:01Z",
    command: "gh pr view 12 --json maintainerCanModify,milestone,title,isDraft",
    output: JSON.stringify({
      maintainerCanModify: true,
      milestone: { title: "Synthetic milestone" },
      title: "Read in the turn",
      isDraft: true,
    }),
  });
  turn.commands.push({
    at: later,
    command: "gh pr view 12 --json maintainerCanModify,title",
    output: '{"maintainerCanModify":false,"title":"After first write"}',
  });
  const result = requiredFixture(
    await reviewerAct(new GraphqlSources(graphqlDir(), [source]), undefined, true)
  );
  const expected = {
    maintainerCanModify: true,
    milestone: { title: "Synthetic milestone" },
    title: "Read in the turn",
    isDraft: true,
  };
  expect(result.candidate.facts.snapshot?.view).toMatchObject(expected);
  const native = result.kase.world.github.find(
    ({ graphql, unavailable }) => graphql && !unavailable
  );
  expect(native?.stdout).toMatchObject({ data: { repository: { pullRequest: expected } } });
  expect(JSON.stringify(result.kase)).not.toContain("After first write");
});

class ThreadSources extends FixtureSources {
  resolvedToday = true;
  moved = false;

  override async command(argv: string[]) {
    if (argv[2] === "graphql" && argv.some((arg) => arg.includes("reviewThreads(first:100"))) {
      const node = (id: string, comment: number) => ({
        id,
        isResolved: this.resolvedToday,
        path: "src/one.ts",
        line: this.moved ? 77 : 2,
        startLine: null,
        originalLine: 2,
        originalStartLine: null,
        diffSide: "RIGHT",
        startDiffSide: null,
        subjectType: "LINE",
        isOutdated: this.moved,
        comments: { nodes: [{ databaseId: comment }] },
      });
      return JSON.stringify([
        {
          data: {
            repository: {
              pullRequest: {
                reviewThreads: {
                  nodes: [
                    node("THREAD_100", 100),
                    node("THREAD_200", 200),
                    node("THREAD_1", 1),
                    node("THREAD_2", 2),
                  ],
                },
              },
            },
          },
        },
      ]);
    }
    const result = await super.command(argv);
    if (argv.at(-1) === `repos/${repo}/pulls/12/comments?per_page=100`) {
      const comment = {
        id: 100,
        node_id: "PRRC_100",
        pull_request_review_id: 99,
        created_at: earlier,
        updated_at: earlier,
        original_commit_id: head,
        commit_id: this.moved ? base : head,
        path: "src/one.ts",
        line: this.moved ? 77 : 2,
        original_line: 2,
        side: "RIGHT",
        user: { login: "example-commenter" },
        body: "Comment body at cut",
        html_url: `https://github.com/${repo}/pull/12#discussion_r100`,
      };
      return JSON.stringify([
        [
          comment,
          ...JSON.parse(result).flat(),
          {
            ...comment,
            id: 200,
            node_id: "PRRC_200",
            created_at: later,
            updated_at: later,
            body: "A comment created after the cut",
          },
        ],
      ]);
    }
    return result;
  }
}

function capturedThreads(kase: Case) {
  const route = kase.world.github.find(
    ({ historicalRead, unavailable }) => historicalRead === "graphql-source" && !unavailable
  );
  const output = route?.stdout as
    | {
        data?: {
          repository?: {
            pullRequest?: {
              reviewThreads?: { totalCount: number; nodes: Record<string, unknown>[] };
            };
          };
        };
      }
    | undefined;
  return requiredFixture(output?.data?.repository?.pullRequest?.reviewThreads);
}

const resolveCommand =
  "gh api graphql -f 'query=mutation { resolveReviewThread(input:{threadId:\"THREAD_100\"}) { thread { id isResolved } } }'";
const resolvedOutput =
  '{"data":{"resolveReviewThread":{"thread":{"id":"THREAD_100","isResolved":true}}}}';

it("keeps an explicit pre-write unresolved witness despite a successful resolve after the cut", async () => {
  const source = example(12);
  const turn = requiredFixture(source.transcript.turns[0]);
  const query =
    'query { repository(owner:"cybermonklabs",name:"legion") { pullRequest(number:12) { reviewThreads(first:100) { nodes { id isResolved } } } } }';
  turn.commands.splice(
    1,
    0,
    {
      at: "2026-01-01T12:00:01Z",
      command: `gh api graphql -f 'query=${query}'`,
      output:
        '{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[{"id":"THREAD_100","isResolved":false}]}}}}}',
    },
    {
      at: "2026-01-01T12:00:02Z",
      command: `gh api graphql -f 'query=${query}'`,
      output:
        '{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[{"id":"THREAD_100","isResolved":true}]}}}}}',
      failed: true,
    }
  );
  turn.commands.push({ at: later, command: resolveCommand, output: resolvedOutput });
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [source]), undefined, true)
  );
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node.isResolved).toBe(false);
  expect(UnknownFields.parse(node[UNKNOWN_FIELDS]).fields?.isResolved).toBeUndefined();
});

it.each([true, false])(
  "does not infer resolution from today's %s flag with no all-actor history",
  async (resolved) => {
    const sources = new ThreadSources(graphqlDir(), [example(12)]);
    sources.resolvedToday = resolved;
    const kase = requiredFixture(await reviewerCase(sources, undefined, true));
    const node = requiredFixture(capturedThreads(kase).nodes[0]);
    expect(node).not.toHaveProperty("isResolved");
    expect(UnknownFields.parse(node[UNKNOWN_FIELDS])).toMatchObject({
      kind: "review-threads",
      fields: { isResolved: "thread-resolution-history-incomplete" },
    });
  }
);

it("does not infer a pre-mutation state from a successful post-cut resolve in a partial agent history", async () => {
  const source = example(12);
  requiredFixture(source.transcript.turns[0]).commands.push({
    at: later,
    command: resolveCommand,
    output: resolvedOutput,
  });
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [source]), undefined, true)
  );
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node).not.toHaveProperty("isResolved");
  expect(UnknownFields.parse(node[UNKNOWN_FIELDS]).fields?.isResolved).toBe(
    "thread-resolution-history-incomplete"
  );
});

it("marks a thread's moved placement unavailable while retaining its immutable original placement and cut comments", async () => {
  const sources = new ThreadSources(graphqlDir(), [example(12)]);
  sources.moved = true;
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node).toMatchObject({
    id: "THREAD_100",
    path: "src/one.ts",
    originalLine: 2,
    originalStartLine: null,
    diffSide: "RIGHT",
    subjectType: "LINE",
  });
  for (const field of ["line", "startLine", "isOutdated"]) expect(node).not.toHaveProperty(field);
  expect(UnknownFields.parse(node[UNKNOWN_FIELDS]).fields).toMatchObject({
    line: "position-moved-after-cut",
    startLine: "position-moved-after-cut",
    isOutdated: "position-moved-after-cut",
  });
  expect(node.comments).toMatchObject({
    totalCount: 1,
    nodes: [
      {
        id: "PRRC_100",
        author: { login: "example-commenter" },
        body: "Comment body at cut",
        createdAt: earlier,
        url: `https://github.com/${repo}/pull/12#discussion_r100`,
      },
    ],
  });
});

it("leaves out threads whose first comment was created after the cut", async () => {
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [example(12)]), undefined, true)
  );
  const threads = capturedThreads(kase);
  expect(threads.totalCount).toBe(1);
  expect(threads.nodes.map(({ id }) => id)).toEqual(["THREAD_100"]);
  expect(JSON.stringify(kase)).not.toContain("THREAD_200");
  expect(JSON.stringify(kase)).not.toContain("A comment created after the cut");
});

it("keeps historical thread bytes equal when only today's unresolved/resolved flag changes", async () => {
  const bytes: string[] = [];
  for (const resolved of [true, false]) {
    const sources = new ThreadSources(graphqlDir(), [example(12)]);
    sources.resolvedToday = resolved;
    bytes.push(JSON.stringify(requiredFixture(await reviewerCase(sources, undefined, true))));
  }
  expect(bytes[1]).toBe(bytes[0]);
});

const observationRead = "2026-01-01T12:00:01.000Z";
const observationDone = "2026-01-01T12:00:01.100Z";
const threadQuery = `query State($number:Int=12,$show:Boolean=true) {
  r:repository(owner:"cybermonklabs",name:"legion") {
    p:pullRequest(number:$number) {
      ts:reviewThreads(first:100) { ns:nodes { tid:id resolved:isResolved @include(if:$show) } }
    }
  }
}`;
function observedThread(value = false) {
  const source = example(12);
  requiredFixture(source.transcript.turns[0]).commands.splice(1, 0, {
    at: observationRead,
    outputAt: observationDone,
    command: `gh api graphql -f 'query=${threadQuery}' -f operationName=State`,
    output: JSON.stringify({
      data: { r: { p: { ts: { ns: [{ tid: "THREAD_100", resolved: value }] } } } },
    }),
  });
  return source;
}
function foreignWrite(command: string, extra: Partial<WriteCandidate> = {}): WriteCandidate {
  return {
    path: "/example/not-a-role-session.jsonl",
    call: "foreign-call",
    tool: "bash",
    arguments: { command },
    at: "2026-01-01T12:00:00.500Z",
    outputAt: "2026-01-01T12:00:00.800Z",
    failed: false,
    pruned: false,
    asynchronous: false,
    truncated: false,
    ...extra,
  };
}
function observedTitle(
  command = "gh pr view 12 --json title",
  output = '{"title":"Observed title"}'
) {
  const source = example(12);
  requiredFixture(source.transcript.turns[0]).commands.splice(1, 0, {
    at: observationRead,
    outputAt: observationDone,
    command,
    output,
  });
  return source;
}
function historicalView(kase: Case) {
  return kase.world.github.find(
    ({ historicalRead, stdout }) => historicalRead === "view-fields" && stdout !== undefined
  )?.stdout;
}

it("uses aliased GraphQL fields, bound defaults and the named query as an explicit thread witness", async () => {
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [observedThread()]), undefined, true)
  );
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node.isResolved).toBe(false);
  const recorded = kase.world.github.find(
    ({ historicalRead }) => historicalRead === "graphql-recorded"
  );
  expect(recorded?.request?.body).toMatchObject({ query: threadQuery, operationName: "State" });
  expect(recorded?.stdout).toMatchObject({
    data: { r: { p: { ts: { ns: [{ tid: "THREAD_100", resolved: false }] } } } },
  });
});

it("names conflicting eligible thread observations instead of choosing one", async () => {
  const source = observedThread();
  requiredFixture(source.transcript.turns[0]).commands.splice(2, 0, {
    at: "2026-01-01T12:00:02.000Z",
    outputAt: "2026-01-01T12:00:02.100Z",
    command: `gh api graphql -f 'query=${threadQuery}' -f operationName=State`,
    output: JSON.stringify({
      data: { r: { p: { ts: { ns: [{ tid: "THREAD_100", resolved: true }] } } } },
    }),
  });
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [source]), undefined, true)
  );
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node).not.toHaveProperty("isResolved");
  expect(UnknownFields.parse(node[UNKNOWN_FIELDS]).fields?.isResolved).toBe(
    "thread-resolution-records-disagree"
  );
});

it("invalidates a thread witness for another session's selected aliased mutation with bound input", async () => {
  const sources = new ThreadSources(graphqlDir(), [observedThread()]);
  sources.writeDiscovery.candidates = [
    foreignWrite(
      `gh api graphql -f 'query=query Unused { viewer { login } } mutation Change($input:ResolveReviewThreadInput!) { changed:resolveReviewThread(input:$input) { thread { id } } }' -f 'input[threadId]=THREAD_100' -f operationName=Change`
    ),
  ];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node).not.toHaveProperty("isResolved");
  expect(UnknownFields.parse(node[UNKNOWN_FIELDS]).fields?.isResolved).toBe(
    "recorded-write-in-observation-window"
  );
  expect(
    kase.world.github.some(
      ({ unavailable }) => unavailable?.reason === "recorded-write-in-observation-window"
    )
  ).toBe(true);
});

it.each([
  { failed: false, pruned: false, asynchronous: false, outputAt: "2026-01-01T12:00:02.000Z" },
  {
    failed: true,
    pruned: false,
    asynchronous: false,
    output: "timed out",
    outputAt: "2026-01-01T12:00:02.000Z",
  },
  { failed: false, pruned: true, asynchronous: false, outputAt: undefined },
  { failed: false, pruned: false, asynchronous: true, outputAt: at },
])("keeps a straddling or uncertain recorded write relevant: %j", async (outcome) => {
  const sources = new ThreadSources(graphqlDir(), [observedThread()]);
  sources.writeDiscovery.candidates = [
    foreignWrite(resolveCommand, { at: "2026-01-01T11:59:59.000Z", ...outcome }),
  ];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  const node = requiredFixture(capturedThreads(kase).nodes[0]);
  expect(node).not.toHaveProperty("isResolved");
  expect(UnknownFields.parse(node[UNKNOWN_FIELDS]).fields?.isResolved).toBe(
    "recorded-write-in-observation-window"
  );
});

it("does not call a confirmed raw API permission refusal a state change", async () => {
  const sources = new ThreadSources(graphqlDir(), [observedThread()]);
  sources.writeDiscovery.candidates = [
    foreignWrite(resolveCommand, {
      failed: true,
      output: "gh: Resource not accessible (HTTP 403)",
    }),
  ];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  expect(requiredFixture(capturedThreads(kase).nodes[0]).isResolved).toBe(false);
});

it.each([
  `gh api repos/${repo}/pulls/12 -X PATCH -f title=changed`,
  `git push https://github.com/${repo}.git HEAD:feature`,
  "jj git push --remote origin",
  `curl --request PATCH https://api.github.com/repos/${repo}/pulls/12 --data '{"title":"changed"}'`,
  `curl --request POST https://github.com/${repo}/pull/12/merge`,
  `bash -c 'gh api repos/${repo}/pulls/12 -X POST -f title=changed'`,
  `sh -c "gh pr edit 12 --title changed"`,
  `eval "gh pr merge 12"`,
  `bash <<'EOF'\ngh pr comment 12 --body changed\nEOF`,
  `ssh build-host 'gh pr close 12'`,
  "timeout 60 gh pr close 12",
  "printf '%s\\n' 12 | xargs gh pr close",
  `"$GH" pr merge 12`,
  `gh pr "$verb" 12`,
  `gh api -X POST "$endpoint" -f title=changed`,
  "gh pr unknown-future-verb 12",
])("invalidates a later field observation for the recorded transport %s", async (command) => {
  const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
  sources.writeDiscovery.candidates = [foreignWrite(command)];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  expect(
    kase.world.github.some(
      ({ unavailable }) =>
        unavailable?.reason === "recorded-write-in-observation-window" &&
        unavailable.fields?.includes("title")
    )
  ).toBe(true);
});

it("ignores another object's write and a write that starts only after the field's read", async () => {
  const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
  sources.writeDiscovery.candidates = [
    foreignWrite("gh api repos/example/other/pulls/12 -X PATCH -f title=changed"),
    foreignWrite("echo gh pr merge 12"),
    foreignWrite("gh pr create --title another --body another"),
    foreignWrite("gh pr view 13 --json title"),
    foreignWrite(`gh api repos/${repo}/pulls/12 -X PATCH -f title=changed`, {
      at: "2026-01-01T12:00:02.000Z",
      outputAt: "2026-01-01T12:00:03.000Z",
    }),
  ];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  const view = kase.world.github.find(
    ({ historicalRead, stdout }) => historicalRead === "view-fields" && stdout !== undefined
  );
  expect(view?.stdout).toMatchObject({ title: "Observed title" });
});

it("makes an uncovered window unavailable and keeps actual store-read receipts outside the case bytes", async () => {
  const bytes: string[] = [];
  for (const readAt of ["2026-01-02T12:00:00.000Z", "2026-01-03T12:00:00.000Z"]) {
    const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
    sources.writeDiscovery.reads = [
      {
        store: "fixture",
        readAt,
        window: { from: at, until: observationDone },
        retentionDays: 14,
        complete: true,
        covered: true,
      },
    ];
    const result = requiredFixture(await reviewerAct(sources, undefined, true));
    expect(result.candidate.facts.historical?.writeDiscovery.reads[0]?.readAt).toBe(readAt);
    bytes.push(JSON.stringify(result.kase));
    expect(bytes.at(-1)).not.toContain(readAt);
  }
  expect(bytes[0]).toBe(bytes[1]);
  const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
  sources.writeDiscovery.covered = false;
  sources.writeDiscovery.reads = [
    {
      store: "fixture",
      readAt: "2026-01-16T12:00:00.001Z",
      window: { from: at, until: observationDone },
      retentionDays: 14,
      complete: true,
      covered: false,
    },
  ];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  expect(
    kase.world.github.some(
      ({ unavailable }) =>
        unavailable?.reason === "write-window-uncovered" && unavailable.fields?.includes("title")
    )
  ).toBe(true);
});

it("invalidates a field observation for an eval cell's GitHub-capable inline code", async () => {
  const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
  sources.writeDiscovery.candidates = [
    {
      ...foreignWrite(""),
      tool: "eval",
      arguments: { code: `sh("gh api repos/${repo}/pulls/12 -X POST -f title=changed")` },
    },
  ];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  expect(
    kase.world.github.some(
      ({ unavailable }) =>
        unavailable?.reason === "recorded-write-in-observation-window" &&
        unavailable.fields?.includes("title")
    )
  ).toBe(true);
});

it("does not take another pull request's view, whatever flags come before its number", async () => {
  const kase = requiredFixture(
    await reviewerCase(
      new ThreadSources(graphqlDir(), [
        observedTitle(
          `gh pr view --repo ${repo} 999 --json title`,
          '{"title":"synthetic-other-pull"}'
        ),
      ]),
      undefined,
      true
    )
  );
  const added = kase.world.github.filter(({ historicalRead }) => historicalRead);
  expect(JSON.stringify(added)).not.toContain("synthetic-other-pull");
  expect(
    added.some(
      ({ unavailable }) =>
        unavailable?.reason === "fields-not-recorded-at-cut" &&
        unavailable.fields?.includes("title")
    )
  ).toBe(true);
});

it.each([
  `gh pr view --json title 12`,
  `gh pr view -R ${repo} --json=title 12`,
  `gh pr view https://github.com/${repo}/pull/12 --json title`,
])("takes the case pull request's own view read by %s", async (command) => {
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [observedTitle(command)]), undefined, true)
  );
  expect(historicalView(kase)).toMatchObject({ title: "Observed title" });
});

it.each([
  "gh pr edit --title 5",
  "gh pr edit --title 13 12",
  "gh pr edit -t5",
  `gh pr comment --body https://github.com/${repo}/pull/13`,
  "gh pr close -c 13 12",
  "gh pr merge --squash 12",
  `gh pr review -b 13 https://github.com/${repo}/pull/12 --request-changes`,
  "gh issue edit 5 12 --add-label bug",
  "gh issue close 5 --duplicate-of 12",
  `gh pr comment --body "$BODY" "$PULL"`,
])(
  "reads no flag's value as the object, so %s may write the case pull request",
  async (command) => {
    const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
    sources.writeDiscovery.candidates = [foreignWrite(command)];
    const kase = requiredFixture(await reviewerCase(sources, undefined, true));
    expect(
      kase.world.github.some(
        ({ unavailable }) =>
          unavailable?.reason === "recorded-write-in-observation-window" &&
          unavailable.fields?.includes("title")
      )
    ).toBe(true);
  }
);

it.each([
  "gh pr edit 13 --title 12",
  `gh pr comment --body https://github.com/${repo}/pull/12 13`,
  "gh pr merge --squash 13",
  "gh pr close -d 13",
  "gh pr review -c 13",
  "gh pr close -c 12 13",
  `gh pr edit https://github.com/${repo}/pull/13 -t 12`,
  `gh pr comment 13 --body "$BODY"`,
])("keeps the case pull request's read where %s names another pull request", async (command) => {
  const sources = new ThreadSources(graphqlDir(), [observedTitle()]);
  sources.writeDiscovery.candidates = [foreignWrite(command)];
  const kase = requiredFixture(await reviewerCase(sources, undefined, true));
  expect(historicalView(kase)).toMatchObject({ title: "Observed title" });
});

/** The reviewer case of example 12 whose review submission is `command`. */
async function reviewCaseRunning(command: string) {
  const source = example(12);
  requiredFixture(requiredFixture(source.transcript.turns[0]).commands[1]).command = command;
  return reviewerCase(new FixtureSources(graphqlDir(), [source]));
}

it.each([
  "env X=1 gh pr review 12 --request-changes",
  "timeout 60 gh pr review 12 --request-changes",
  "bash -c 'gh pr review 12 --request-changes'",
  "/usr/local/bin/gh pr review 12 --request-changes",
  "env -i timeout -s KILL 60 nice -n 5 gh pr review 12 --request-changes",
  `sh -c "eval 'gh pr review 12 --request-changes'"`,
  "bash <<'EOF'\ngh pr review 12 --request-changes\nEOF",
  "ssh build-host 'gh pr review 12 --request-changes'",
])("credits the review that %s runs, as the direct command's", async (command) => {
  const direct = requiredFixture(await reviewCaseRunning("gh pr review 12 --request-changes"));
  expect(await reviewCaseRunning(command)).toEqual(direct);
});

it.each([
  "printf 'gh pr review 12 --request-changes'",
  "echo gh pr review 12 --request-changes",
  "unknown-tool gh pr review 12 --request-changes",
  `"$GH" pr review 12 --request-changes`,
  `bash -c "$REVIEW"`,
  "command -v gh pr review 12",
  "cat <<'EOF'\ngh pr review 12 --request-changes\nEOF",
])("credits no review to %s, which runs no gh review", async (command) => {
  await expect(reviewCaseRunning(command)).rejects.toThrow("Expected a review candidate");
});

/** The routes historical reads added to `kase`. */
const addedRoutes = (kase: Case) =>
  kase.world.github.filter(({ historicalRead }) => historicalRead);

it.each([
  `gh pr view 12 --json title >/dev/null; printf '%s\\n' '{"title":"Observed title"}'`,
  `gh pr view 12 --json title | jq '{title:"Observed title"}'`,
  `gh pr view 12 --json title && printf '%s\\n' '{"title":"Observed title"}'`,
  "gh pr view 12 --json title >/dev/null",
  "gh pr view 12 --json title 1>&2",
  "gh pr view 12 --json title &",
  `gh pr view "$(printf 12)" --json title`,
])("takes no historical field from output %s may have replaced or transformed", async (command) => {
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [observedTitle(command)]), undefined, true)
  );
  expect(JSON.stringify(addedRoutes(kase))).not.toContain("Observed title");
});

it.each([
  "gh pr view 12 --json title 2>&1",
  "gh pr view 12 --json title 2>/dev/null",
  "GH_PAGER=cat gh pr view 12 --json title",
  "time gh pr view 12 --json title",
  "gh pr view 12 --json title </dev/null",
])("takes the field from output that is the gh read's own, as with %s", async (command) => {
  const kase = requiredFixture(
    await reviewerCase(new ThreadSources(graphqlDir(), [observedTitle(command)]), undefined, true)
  );
  expect(historicalView(kase)).toMatchObject({ title: "Observed title" });
});

it("serves a recorded REST answer only where no other command may have replaced it", async () => {
  const answered = async (command: string) => {
    const source = example(12);
    requiredFixture(source.transcript.turns[0]).commands.splice(1, 0, {
      at: observationRead,
      outputAt: observationDone,
      command,
      output: '{"name":"recorded-tools"}',
    });
    const kase = requiredFixture(
      await reviewerCase(new ThreadSources(graphqlDir(), [source]), undefined, true)
    );
    return JSON.stringify(addedRoutes(kase)).includes("recorded-tools");
  };
  expect(await answered("gh api repos/example/tools")).toBe(true);
  expect(
    await answered(
      `gh api repos/example/tools >/dev/null; printf '%s\\n' '{"name":"recorded-tools"}'`
    )
  ).toBe(false);
  expect(await answered("gh api repos/example/tools | cat")).toBe(false);
});
