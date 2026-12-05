import { expect, it } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  at,
  author,
  base,
  exampleCandidate,
  findingText,
  head,
  issue,
  noStores,
  reader,
  repo,
  review,
} from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import type { Check, Result } from "./own-work-search-model";
import { type Candidate, caseFor, Replay, testerEvidence } from "./own-work-search-replay";
import { pullSnapshot, Sources } from "./own-work-search-sources";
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
