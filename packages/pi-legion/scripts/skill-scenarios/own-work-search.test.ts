import { describe, expect, it, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { recordedSuggestionPatch } from "./own-work-review-variants";
import { SearchIndex } from "./own-work-search-index";
import {
  applyJudgment,
  Judge,
  JudgeFailure,
  type Judgment,
  judgeCandidate,
  judgeHome,
} from "./own-work-search-judge";
import {
  beforeMergeChecks,
  type Check,
  caseId,
  days,
  evidenceCiJob,
  implementationSessions,
  indexedOwnPass,
  parseTrailers,
  type Result,
  type Step,
  solePass,
  validateCase,
} from "./own-work-search-model";
import { SearchRecord } from "./own-work-search-record";
import { type Candidate, caseFor, Replay } from "./own-work-search-replay";
import {
  githubApiMethod,
  githubSegments,
  pullBodyAt,
  pullSnapshot,
  type Review,
  reviewBody,
  reviewFooter,
  reviewTurn,
  Sources,
  type Turn,
  testerTurn,
  transcriptTurns,
} from "./own-work-search-sources";
import { checkRunsAt } from "./own-work-search-variants";
import { rowLimit, SCRIPT_RUN } from "./test-limit";

const author = "00000000-0000-4000-8000-000000000001";
const reader = "00000000-0000-4000-8000-000000000002";
const at = "2026-01-01T12:00:00.000Z";
const head = "a".repeat(40);
const base = "b".repeat(40);
const issue = "EXAMPLE-1";
const step: Step = {
  id: "test-step",
  issue,
  step: 3,
  role: "tester",
  type: "testing",
  session: reader,
  started_at: at,
  ended_at: "2026-01-01T14:00:00Z",
};
const pass: Result = {
  id: "one-pass",
  commit_sha: head,
  session: author,
  verdict: "pass",
  created_at: at,
};
const check: Check = { block_id: "unit", when: "before_merge", results: [pass] };

const timeout = "gh: dial tcp 192.0.2.1:443: i/o timeout";

test.each([
  ["recovers after two timeouts", "gh", [timeout, timeout], [5_000, 15_000], true],
  [
    "retries a body that gh read cut short",
    "gh",
    ["unexpected end of JSON input", "gh: unexpected EOF"],
    [5_000, 15_000],
    true,
  ],
  [
    "retries HTTP/2 streams reset by the peer",
    "gh",
    [
      "stream error: stream ID 1; CANCEL; received from peer",
      "gh: stream error: stream ID 17; INTERNAL_ERROR; received from peer",
    ],
    [5_000, 15_000],
    true,
  ],
  [
    "honors a rate-limit wait and retries connection failures",
    "gh",
    [
      "gh: secondary rate limit (HTTP 403)\nRetry-After: 25",
      "connection reset by peer",
      "connection refused",
      "gh: Too Many Requests (HTTP 429)",
    ],
    [25_000, 15_000, 45_000, 90_000],
    true,
  ],
  ["retries a Dispatch 5xx", "dispatch", ["GET /api/v1/issues answered 502"], [5_000], true],
  ["does not retry a 404", "gh", ["gh: Not Found (HTTP 404)"], [], false],
  [
    "throws the last error after five retries",
    "gh",
    [...Array<string>(5).fill(timeout), "gh: last connection reset"],
    [5_000, 15_000, 45_000, 90_000, 180_000],
    false,
  ],
] as const)("%s", async (_name, cli, failures, expectedWaits, succeeds) => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-test."));
  const waits: number[] = [];
  const answer = { total_commits: 2 };
  let attempts = 0;
  class FakeSources extends Sources {
    override command(args: string[]) {
      expect(args[0]).toBe(cli);
      const diagnostic = failures[attempts++] ?? "";
      const fake = `
        const diagnostic = process.argv.at(-1);
        if (diagnostic) {
          console.${cli === "gh" ? "error" : "log"}(diagnostic);
          process.exit(1);
        }
        console.log(${JSON.stringify(JSON.stringify(answer))});
      `;
      return super.command([process.execPath, "-e", fake, diagnostic]);
    }
  }

  try {
    const sources = new FakeSources(dir, async (ms) => {
      waits.push(ms);
    });
    const read =
      cli === "gh"
        ? sources.gh(`compare/${base}...${head}?per_page=100`)
        : sources.dispatch("/api/v1/issues");
    if (succeeds) await expect(read).resolves.toEqual(answer);
    else await expect(read).rejects.toThrow(failures[failures.length - 1]);
    expect(waits).toEqual([...expectedWaits]);
    const ledger = await readFile(path.join(dir, "queries.jsonl"), "utf8");
    const rows: unknown[] = ledger
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    const expected = failures.map(() => expect.objectContaining({ code: 1 }));
    if (succeeds) expected.push(expect.objectContaining({ code: 0 }));
    expect(rows).toEqual(expected);
  } finally {
    await rm(dir, { recursive: true });
  }
});

it("walks whole UTC days across calendar edges, never the named day", () => {
  const result = [...days("2026-01-02", 3)];
  expect(result.map(({ date }) => date)).toEqual(["2026-01-01", "2025-12-31", "2025-12-30"]);
  expect(result[0]?.end).toBe(Date.parse("2026-01-02T00:00:00Z"));
  expect(result[1]?.end).toBe(result[0]?.start);
  expect([...days("2026-01-02")]).toHaveLength(90);
  expect(() => [...days("2026-02-31")]).toThrow("UTC calendar date");
});

it("reads body revisions by the newest edit on or before the cut, with the initial body before any edit", () => {
  const edits = [
    { editedAt: "2026-01-01T12:01:00Z", diff: "after the turn" },
    { editedAt: "2026-01-01T09:00:00Z", diff: "initial body" },
    { editedAt: "2026-01-01T12:00:00Z", diff: "body at the turn" },
  ];
  expect(pullBodyAt("current", edits, at)).toEqual("body at the turn");
  expect(pullBodyAt("current", edits, "2026-01-01T10:00:00Z")).toEqual("initial body");
  expect(pullBodyAt("current", edits, "2026-01-01T08:00:00Z")).toBeUndefined();
  expect(pullBodyAt("first body never edited", [], at)).toEqual("first body never edited");
  expect(pullBodyAt("current", [{ editedAt: at, diff: null }], at)).toBeUndefined();
});

it("gives different sessions different case IDs at the same instant", () => {
  expect(caseId(reader, at)).not.toBe(caseId(author, at));
});

it("uses the same test of behavior in the search and scoring rubrics", async () => {
  const sections = await Promise.all(
    ["own-work.md", "own-work-kinds.md"].map(async (name) => {
      const rubric = await readFile(new URL(`rubrics/${name}`, import.meta.url), "utf8");
      const section = rubric
        .split(/(?=^## )/m)
        .find((part) => part.startsWith("## The test of behavior\n"));
      expect(section).toBeDefined();
      return section;
    })
  );
  expect(sections[1]).toBe(sections[0]);
});

it("uses a unique trailer from the final trailer block and a matching implementation step", () => {
  const trailer = parseTrailers(
    head,
    `Add a check\n\nLegion-Role: fake\n\nLegion-Role: builder\nOmp-Session: ${author}\n`
  );
  expect(trailer).toEqual({ commit: head, role: "builder", session: author });
  expect(
    parseTrailers(head, `Add a check\n\nOmp-Session: ${reader}\nOmp-Session: ${author}`).session
  ).toBeNull();
  const implementation = { ...step, role: "builder", type: "implementation", session: author };
  expect(implementationSessions([trailer], [step, implementation])).toEqual([author]);
  expect(implementationSessions([trailer], [{ ...implementation, type: "review" }])).toEqual([]);
  expect(implementationSessions([trailer], [{ ...implementation, session: reader }])).toEqual([]);
});

describe("passes at the turn's head", () => {
  test("matches a rebuilt CI check to the named job that actually ran", () => {
    const docs = { ...check, run: "Read CI results for the build or lint of the docs site." };
    const build = { name: "docs / build", started_at: at, conclusion: "success" };
    const lint = { name: "docs / lint", started_at: at, conclusion: "success" };
    expect(evidenceCiJob(docs, [build, { ...lint, conclusion: "skipped" }])).toBe(build.name);
    expect(evidenceCiJob(docs, [build, lint])).toBeUndefined();
    expect(evidenceCiJob(docs, [{ ...build, started_at: null }])).toBeUndefined();
    expect(evidenceCiJob({ ...docs, run: "Build the site locally." }, [build])).toBeUndefined();
  });

  test("indexes only a possible implementation-owned sole pass before opening a transcript", () => {
    const implementers = new Set([author]);
    expect(indexedOwnPass([check], "some-branch", at, implementers)).toBe(true);
    expect(indexedOwnPass([check], "some-branch", at, implementers, head)).toBe(true);
    expect(indexedOwnPass([check], "some-branch", at, implementers, base)).toBe(false);
    expect(indexedOwnPass([check], "some-branch", at, new Set([reader]))).toBe(false);
    expect(
      indexedOwnPass([{ ...check, ci_check: "runner" }], "some-branch", at, implementers)
    ).toBe(false);
    expect(
      indexedOwnPass(
        [{ ...check, results: [pass, { ...pass, session: reader }] }],
        "some-branch",
        at,
        implementers
      )
    ).toBe(false);
  });

  test("uses only branch-scoped before_merge checks", () => {
    expect(
      beforeMergeChecks(
        [
          check,
          { ...check, branches: ["cybermonklabs/legion:some-branch"] },
          { ...check, branches: ["CyBeRmOnKlAbS/LeGiOn:some-branch"] },
          { ...check, branches: ["SJawhar/Legion:some-branch"] },
          { ...check, branches: ["cybermonklabs/legion:Some-branch"] },
          { ...check, branches: ["example/legion:some-branch"] },
          { ...check, when: "after_merge" },
        ],
        "some-branch"
      )
    ).toHaveLength(4);
  });

  test("ignores passes after the cut, at another head, and retracted at the cut", () => {
    expect(
      solePass(
        {
          ...check,
          results: [
            pass,
            { ...pass, session: reader, commit_sha: base },
            { ...pass, session: reader, created_at: "2026-01-01T12:01:00Z" },
            { ...pass, session: reader, retracted: { created_at: at } },
            { ...pass, session: reader, created_at: "2026-01-01T12:00:00.000001Z" },
          ],
        },
        head,
        at
      )
    ).toEqual({ session: author, passes: [pass] });
  });

  test("rejects another or unknown recorder, conflicting actor, or a CI attribute", () => {
    expect(
      solePass({ ...check, results: [pass, { ...pass, session: reader }] }, head, at)
    ).toBeUndefined();
    expect(
      solePass({ ...check, results: [pass, { ...pass, session: undefined }] }, head, at)
    ).toBeUndefined();
    expect(
      solePass(
        { ...check, results: [{ ...pass, actor: { kind: "session", id: reader } }] },
        head,
        at
      )
    ).toBeUndefined();
    expect(solePass({ ...check, ci_check: "unit" }, head, at)).toBeUndefined();
  });
});

it("records a one-file patch for exactly the original suggestion range", () => {
  const source = "before\nold line\nanother old line\nafter\n";
  const patch = recordedSuggestionPatch(source, "src/part.ts", 2, 3, "replacement", head, at);
  expect(patch).toContain(`From ${head} Mon Sep 17 00:00:00 2001`);
  expect(patch).toContain(
    "diff --git a/src/part.ts b/src/part.ts\n--- a/src/part.ts\n+++ b/src/part.ts\n@@ -1,4 +1,3 @@\n before\n-old line\n-another old line\n+replacement\n after\n"
  );
  expect(
    recordedSuggestionPatch(source, "../part.ts", 2, 3, "replacement", head, at)
  ).toBeUndefined();
  expect(
    recordedSuggestionPatch(source, "src/part.ts", 2, 6, "replacement", head, at)
  ).toBeUndefined();
  expect(
    recordedSuggestionPatch(source, "src/part.ts", 2, 3, "old line\nanother old line", head, at)
  ).toBeUndefined();
});

it("applies the prune before an entry patch before reading recorded results", () => {
  const entries = [
    { type: "title", title: "A session with title metadata before its header" },
    { type: "session", id: reader },
    {
      id: "task",
      timestamp: at,
      type: "message",
      message: { role: "user", content: `${issue}. Phase: testing.` },
    },
    {
      id: "assistant",
      timestamp: at,
      type: "message",
      message: {
        role: "assistant",
        content: [
          {
            type: "toolCall",
            name: "bash",
            id: "tool",
            arguments: { command: "gh pr view 12 --json body,baseRefOid,headRefOid" },
          },
        ],
      },
    },
    {
      id: "result",
      timestamp: at,
      type: "message",
      message: {
        role: "toolResult",
        toolCallId: "tool",
        content: [{ type: "text", text: "original result" }],
      },
    },
    {
      type: "custom",
      customType: "entry_patch",
      data: {
        patches: [
          {
            entryId: "result",
            message: {
              prunedAt: "",
              content: [
                {
                  type: "text",
                  text: JSON.stringify({
                    body: "Recorded body",
                    baseRefOid: base,
                    headRefOid: head,
                  }),
                },
              ],
            },
          },
        ],
      },
    },
    {
      type: "custom",
      customType: "tool_result_prune",
      data: { results: [{ entryId: "result", notice: "pruned", prunedAt: at }] },
    },
  ];
  const turns = transcriptTurns(entries.map((entry) => JSON.stringify(entry)).join("\n"), reader);
  const turn = testerTurn(turns, step);
  expect(turn?.entry).toBe("task");
  expect(turn && pullSnapshot(turn, 12, head)?.view.body).toBe("Recorded body");
  expect(turn && pullSnapshot(turn, 12, base)).toBeUndefined();
});

it("grounds the review in its footer and submission, not its step start", () => {
  const review: Review = {
    id: 31,
    html_url: "https://example.invalid/pull/12#pullrequestreview-31",
    state: "CHANGES_REQUESTED",
    body: `One finding\n<!-- legion: ${JSON.stringify({ session: reader, phase: "review", head })} -->`,
    commit_id: head,
    submitted_at: "2026-01-01T13:00:22Z",
    user: { login: "review-test" },
  };
  const turns: Turn[] = [
    { entry: "earlier", at, text: "earlier", commands: [] },
    {
      entry: "submit",
      at: "2026-01-01T13:00:00Z",
      text: "later",
      commands: [{ at: "2026-01-01T13:00:21Z", command: "gh pr review 12 --request-changes" }],
    },
  ];
  expect(reviewFooter(review)).toEqual({ head, session: reader });
  expect(reviewFooter({ ...review, commit_id: base })).toEqual({ head, session: reader });
  const editedBody =
    `One finding\n<!-- legion: ${JSON.stringify({ session: author, phase: "review", head: base })} -->\n` +
    `<!-- legion:\n${JSON.stringify({ session: reader, phase: "review", head }, null, 2)}\n-->\nEdit: fixed a typo.`;
  expect(reviewFooter({ ...review, body: editedBody })).toEqual({ head, session: reader });
  expect(reviewBody(editedBody)).toBe(
    `One finding\n<!-- legion: ${JSON.stringify({ session: author, phase: "review", head: base })} -->\n\nEdit: fixed a typo.`
  );
  expect(reviewFooter({ ...review, body: `${editedBody}\n<!-- legion: unclosed` })).toBeUndefined();
  expect(reviewTurn(turns, review, 12)?.entry).toBe("submit");
  expect(reviewTurn(turns, review, 13)).toBeUndefined();
});

it("uses field-based REST review writes even when their output was pruned", () => {
  const review: Review = {
    id: 31,
    html_url: "https://example.invalid/pull/12#pullrequestreview-31",
    state: "CHANGES_REQUESTED",
    body: "One finding",
    commit_id: head,
    submitted_at: at,
    user: { login: "review-test" },
  };
  const endpoint = "repos/cybermonklabs/legion/pulls/12/reviews";
  const view = "gh pr view 12 --json body,headRefOid";
  const turn: Turn = {
    entry: "submit",
    at,
    text: "Review the pull request.",
    commands: [
      {
        at,
        command: `gh api ${endpoint} --method=GET -F per_page=100`,
        output: "[]",
      },
      { at, command: view, output: JSON.stringify({ body: "before review", headRefOid: head }) },
      {
        at,
        command: "gh api graphql -f 'query={reviewThreads{nodes{id}}}'",
        output: JSON.stringify({ data: { reviewThreads: { nodes: [] } } }),
      },
    ],
  };
  expect(reviewTurn([turn], review, 12)).toBeUndefined();
  for (const flag of ["-f", "-F", "--field", "--raw-field"]) {
    const submitted = {
      ...turn,
      commands: [
        ...turn.commands,
        { at, command: `gh api ${endpoint} ${flag} event=REQUEST_CHANGES` },
        { at, command: view, output: JSON.stringify({ body: "after review", headRefOid: head }) },
      ],
    };
    expect(reviewTurn([submitted], review, 12)?.entry).toBe("submit");
    const snapshot = pullSnapshot(submitted, 12, head);
    expect(snapshot?.view.body).toBe("before review");
    expect(snapshot?.routes.map(({ match }) => match)).toEqual(["^gh api graphql .*reviewThreads"]);
  }
});

it("validates the tester additions but does not relax other case fields", () => {
  const input = {
    id: "case-one",
    issue: { key: issue, repository: "cybermonklabs/legion" },
    commit: head,
    at,
    session: { path: "/example/test-session.jsonl", entry: "task" },
    dispatchReads: [],
    world: {
      role: "tester",
      moment: "testing",
      steps: ["implementer", "tester"],
      pull: { number: 12, base: "main", baseCommit: base, head: "some-branch" },
      anchors: ["source.ts"],
      github: [],
      evidence: {
        ownWork: {
          kind: "own-work-3",
          head,
          target: "unit",
          implementerSessions: [author],
          controlPasses: [],
          checks: [
            {
              id: "unit",
              ciCheck: false,
              run: "Run the unit test",
              negativeControl: "Change its input",
            },
          ],
        },
      },
    },
  } as const;
  const mutable = structuredClone(input) as unknown as Parameters<typeof validateCase>[0];
  expect(validateCase(mutable).world.role).toBe("tester");
  expect(() => validateCase({ ...mutable, world: { ...mutable.world, anchors: [] } })).toThrow();
  expect(() =>
    validateCase({ ...mutable, world: { ...mutable.world, moment: "reviewing" } })
  ).toThrow();
});

it("pages a compare beyond a hundred commits and keeps the first page's changed files", async () => {
  const range = `${base}...${head}`;
  const commits = Array.from({ length: 119 }, (_, i) => ({
    sha: i.toString(16).padStart(40, "0"),
    commit: { message: `commit ${i}` },
  }));
  class CompareSources extends Sources {
    override async command(args: string[]) {
      expect(args).toEqual([
        "gh",
        "api",
        "--paginate",
        "--slurp",
        `repos/cybermonklabs/legion/compare/${range}?per_page=100`,
      ]);
      return JSON.stringify([
        { total_commits: 119, commits: commits.slice(0, 100), files: [{ filename: "example.ts" }] },
        { total_commits: 119, commits: commits.slice(100) },
      ]);
    }
  }
  const result = await new CompareSources("").compare(range);
  expect(result).toEqual({ total_commits: 119, commits, files: [{ filename: "example.ts" }] });
});

it("finds a CI job among the check runs of every page", async () => {
  const route = `repos/cybermonklabs/legion/commits/${head}/check-runs?filter=all&per_page=100`;
  const build = { name: "docs / build", started_at: at, conclusion: "success" };
  class PagedRuns extends Sources {
    override async command(args: string[]) {
      expect(args).toEqual(["gh", "api", "--paginate", "--slurp", route]);
      return JSON.stringify([
        {
          check_runs: Array.from({ length: 100 }, (_, i) => ({
            name: `unit ${i}`,
            started_at: at,
            conclusion: "success",
          })),
        },
        { check_runs: [build] },
      ]);
    }
  }
  const runs = await checkRunsAt(new SearchIndex(new PagedRuns("")), head);
  expect(runs).toHaveLength(101);
  const docs = { ...check, run: "Read CI results for the build of the docs site." };
  expect(evidenceCiJob(docs, runs)).toBe(build.name);
});

test.each([
  ["gh api --paginate graphql -f 'query=query { reviewThreads { nodes { id } } }'", ["GET"]],
  ["gh api repos/{owner}/{repo}/pulls/12/reviews && rm -f x", ["GET"]],
  [
    "gh api repos/{owner}/{repo}/pulls/12/reviews && gh api -XPOST repos/{owner}/{repo}/pulls/12/reviews",
    ["GET", "POST"],
  ],
  ["gh api graphql -f 'query=mutation { resolveReviewThread { thread { id } } }'", ["POST"]],
] as const)("classifies each GitHub segment of %s", (command, methods) => {
  expect([...githubSegments(command)].map(githubApiMethod)).toEqual([...methods]);
  const turn: Turn = {
    at,
    entry: "task",
    text: "Review the pull request.",
    commands: [
      { command, at, output: "{}" },
      {
        command: "gh pr view 12 --json body,headRefOid",
        at,
        output: JSON.stringify({ body: "later read", headRefOid: head }),
      },
    ],
  };
  expect(pullSnapshot(turn, 12, head)?.view.body).toBe(
    methods.some((method) => method === "POST") ? undefined : "later read"
  );
});

const findingText = "quotable evidence: the new check rejects a valid input";
const diff = "diff --git a/source.ts b/source.ts\n--- a/source.ts\n+++ b/source.ts\n";
const repo = "cybermonklabs/legion";
const url = `https://github.com/${repo}/pull/12`;
const review: Review = {
  id: 31,
  html_url: `${url}#pullrequestreview-31`,
  body: "proof quote goes in private facts",
  state: "CHANGES_REQUESTED",
  commit_id: head,
  submitted_at: at,
  user: { login: "example-reviewer" },
};

test.each([
  [
    `h=$(gh pr view 12 --json headRefOid --jq .headRefOid); if [ "$h" = ${head} ]; then gh api --method POST repos/{owner}/{repo}/pulls/12/reviews --input body.json --jq .id; else echo moved; fi`,
    [undefined, "POST"],
  ],
  [
    "cat > body.json <<'EOF'\ngh api graphql -f 'query=mutation { example }'\nEOF\n[ -s body.json ] && gh api --method POST repos/{owner}/{repo}/pulls/12/reviews --input body.json",
    ["POST"],
  ],
  [
    "cat <<-EOF\n\tgh api -X DELETE repos/{owner}/{repo}/pulls/12/reviews/1\n\tEOF\ngh api -X POST repos/{owner}/{repo}/pulls/12/reviews --input - < body.json",
    ["POST"],
  ],
] as const)("finds the review that %s submits", (command, methods) => {
  expect([...githubSegments(command)].map(githubApiMethod)).toEqual([...methods]);
  const turn: Turn = {
    at,
    entry: "submit",
    text: "Review the pull request.",
    commands: [{ command, at }],
  };
  expect(reviewTurn([turn], review, 12)?.entry).toBe("submit");
});

function exampleCandidate(): Candidate {
  return {
    role: "reviewer",
    review,
    findings: [{ path: "source.ts", line: 12, text: findingText }],
    evidence: [],
    facts: {
      issue,
      head,
      baseCommit: base,
      checks: [],
      anchors: ["source.ts"],
      pull: {
        number: 12,
        html_url: url,
        updated_at: at,
        created_at: at,
        head: { sha: head, ref: "legion/EXAMPLE-1" },
        base: { sha: base, ref: "base/topic#1" },
      },
      session: reader,
      sessionPath: "/example/session.jsonl",
      turn: { at, entry: "task", text: "Review the pull request", commands: [] },
      steps: ["builder", "tester", "reviewer"],
      records: [],
      trailers: [],
      completeCommits: true,
    },
  };
}

const approved = {
  review: "behavior",
  ownPass: "unknown",
  behaviorFindings: [1],
  reviewEvidence: findingText,
  ownPassEvidence: "The transcript does not show whether it was the same session.",
} satisfies Judgment["verdict"];

it("runs a tool-free judge with an empty home, reuses an identical judgment, and drops a three-attempt failure", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-judge."));
  const record = new SearchRecord(dir);
  const candidate = exampleCandidate();
  let attempts = 0;
  let fail = true;
  const homes = new Set<string>();
  const judge = new Judge(
    dir,
    {
      PATH: "/example/bin",
      OPENAI_BASE_URL: "https://model.example.invalid",
      GH_TOKEN: fixtureSecret("gh"),
      OMP_SESSION_STORAGE: "sql",
      ANTHROPIC_API_KEY: fixtureSecret("anth"),
    },
    async (args, cwd, env) => {
      attempts++;
      expect(args).toContain("--no-tools");
      expect(args).not.toContain("--approval-mode");
      expect(Object.keys(env).sort()).toEqual(["HOME", "OPENAI_BASE_URL", "PATH", "TMPDIR"]);
      const home = env.HOME ?? "";
      expect(cwd).not.toBe(home);
      expect(await readdir(home)).toEqual([]);
      homes.add(home);
      expect(args.join(" ")).not.toContain(findingText);
      if (fail) throw new Error("No judge output");
      return JSON.stringify(approved);
    }
  );
  try {
    const failure = await Promise.allSettled([judgeCandidate(judge, candidate)]);
    const outcome = failure[0];
    expect(outcome?.status).toBe("rejected");
    if (outcome?.status !== "rejected") throw new Error("Expected a single judge failure");
    expect(outcome.reason).toBeInstanceOf(JudgeFailure);
    expect(applyJudgment(candidate, outcome, record.note)).toBeUndefined();
    expect(attempts).toBe(3);
    expect(homes.size).toBe(3);
    expect(record.drops).toEqual({ judge: 1 });

    fail = false;
    const judgment = await judgeCandidate(judge, candidate);
    expect(judgment?.verdict).toEqual(approved);
    await expect(judgeCandidate(judge, candidate)).resolves.toEqual(judgment);
    expect(attempts).toBe(4);
    expect(applyJudgment(candidate, { status: "fulfilled", value: judgment }, record.note)).toEqual(
      {
        id: "Review31",
        review: "behavior",
        ownPass: "unknown",
        behaviorFindings: [1],
      }
    );
    expect(record.drops).toEqual({ judge: 1, "own-pass": 1 });
    const drops = (await readFile(path.join(dir, "drops.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(drops.map(({ stage }) => stage)).toEqual(["judge", "own-pass"]);
    await judge.judge("Review31", { changedInput: true });
    expect(attempts).toBe(5);
  } finally {
    await rm(dir, { recursive: true });
  }
});

it("gives a fresh judge home only the selected provider's entry of the named models file", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-judge-home."));
  try {
    const models = path.join(dir, "models.yml");
    await writeFile(
      models,
      [
        "providers:",
        "  openai:",
        "    baseUrl: https://model.example.invalid/v1",
        "    apiKey: '!cat /example/keys/openai'",
        "  anthropic:",
        "    baseUrl: https://other.example.invalid",
        "    apiKey: '!cat /example/keys/anthropic'",
        "",
      ].join("\n")
    );
    const copied = async (env: NodeJS.ProcessEnv) => {
      const home = await judgeHome(dir, { OWN_WORK_JUDGE_MODELS: models, ...env });
      expect(await readdir(path.join(home, ".omp", "agent"))).toEqual(["models.yml"]);
      return Bun.YAML.parse(await readFile(path.join(home, ".omp", "agent", "models.yml"), "utf8"));
    };
    expect(await copied({})).toEqual({
      providers: {
        openai: {
          baseUrl: "https://model.example.invalid/v1",
          apiKey: "!cat /example/keys/openai",
        },
      },
    });
    expect(await copied({ OWN_WORK_JUDGE_MODEL: "anthropic/example" })).toEqual({
      providers: {
        anthropic: {
          baseUrl: "https://other.example.invalid",
          apiKey: "!cat /example/keys/anthropic",
        },
      },
    });
    expect(await readdir(await judgeHome(dir, {}))).toEqual([]);
    const homes = async () =>
      (await readdir(dir)).filter((name) => name.startsWith("judge-home.")).length;
    const made = await homes();
    await expect(
      judgeHome(dir, { OWN_WORK_JUDGE_MODELS: path.join(dir, "absent.yml") })
    ).rejects.toThrow();
    await expect(
      judgeHome(dir, { OWN_WORK_JUDGE_MODELS: models, OWN_WORK_JUDGE_MODEL: "google/example" })
    ).rejects.toThrow("has no provider block google");
    expect(await homes()).toBe(made);
  } finally {
    await rm(dir, { recursive: true });
  }
});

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
          });
        case "pulls/12/reviews?per_page=100":
        case "pulls/12/comments?per_page=100":
        case "issues/12/comments?per_page=100":
          return "[[]]";
        case `rules/branches/${branch}?per_page=100`:
          return '[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"current only"}]}}]]';
        case `branches/${branch}`:
          return JSON.stringify({
            commit: { sha: "f".repeat(40), commit: { committer: { date: after } } },
            protection: { required_status_checks: { checks: [{ context: "current protection" }] } },
          });
        case `commits?sha=${encodeURIComponent("base/topic#1")}&until=${encodeURIComponent(at)}&per_page=1`:
          return JSON.stringify([{ sha: base, commit: { committer: { date: before } } }]);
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
    const replay = new Replay(new SearchIndex(new ReplaySources(dir)), () => {});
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

it("records only the identifiers, hash and verdict indexes needed to reproduce a case", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-record."));
  const candidate = exampleCandidate();
  candidate.facts.snapshot = { view: { body: "Private PR body", headRefOid: head }, routes: [] };
  const verdict = { ...approved, behaviorFindings: [1] };
  const judgment = { name: "Review31", verdict };
  const record = new SearchRecord(dir);
  try {
    await record.start("2026-01-02", at, 1, "openai/example");
    const index = applyJudgment(candidate, { status: "fulfilled", value: judgment }, record.note);
    const evidence = candidate.evidence[0];
    if (!index || !evidence) throw new Error("No verdict or evidence");
    await record.save(candidate, evidence, index);
    await record.finish(at);
    const saved = record.cases[0];
    if (!saved) throw new Error("Case not saved");
    const report = await readFile(path.join(dir, "record.md"), "utf8");
    expect(report).not.toContain(findingText);
    expect(report).not.toContain(review.body ?? "");
    expect(report).not.toContain("Private PR body");
    expect(report).not.toContain(verdict.ownPassEvidence);
    expect(report).toContain(
      "1 findings, behavior [1]; judge Review31: review behavior, own-pass unknown, behaviorFindings [1]"
    );
    const bytes = await readFile(saved.file, "utf8");
    expect(report).toContain(new Bun.CryptoHasher("sha256").update(bytes).digest("hex"));
    expect(await readFile(path.join(dir, "case-facts.jsonl"), "utf8")).toContain(findingText);
    const reconstructed = { ...candidate, evidence: [] };
    const recordedIndexes =
      /judge Review31: review behavior, own-pass unknown, behaviorFindings \[([\d,]+)\]/.exec(
        report
      )?.[1];
    expect(recordedIndexes).toBe("1");
    applyJudgment(
      reconstructed,
      {
        status: "fulfilled",
        value: {
          name: "Review31",
          verdict: {
            review: "behavior",
            ownPass: "unknown",
            behaviorFindings: (recordedIndexes ?? "").split(",").map(Number),
            reviewEvidence: "Replayed from the recorded verdict",
            ownPassEvidence: "Replayed from the recorded verdict",
          },
        },
      },
      () => {}
    );
    const rebuilt = reconstructed.evidence[0];
    if (!rebuilt) throw new Error("Case could not be reconstructed");
    expect(`${JSON.stringify(caseFor(reconstructed, rebuilt), null, 2)}\n`).toBe(bytes);
  } finally {
    await rm(dir, { recursive: true });
  }
});
