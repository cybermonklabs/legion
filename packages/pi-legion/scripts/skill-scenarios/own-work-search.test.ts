import { describe, expect, it, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { recordedSuggestionPatch } from "./own-work-review-variants";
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
import {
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
          { ...check, branches: ["example/repo:some-branch"] },
          { ...check, when: "after_merge" },
        ],
        "some-branch"
      )
    ).toHaveLength(2);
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
