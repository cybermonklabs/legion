import { expect, it, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  at,
  author,
  base,
  head,
  issue,
  noStores,
  reader,
  review,
  step,
} from "./own-work-search-fixtures";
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
    const sources = new FakeSources(dir, noStores, async (ms) => {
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
  const result = await new CompareSources("", noStores).compare(range);
  expect(result).toEqual({ total_commits: 119, commits, files: [{ filename: "example.ts" }] });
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
