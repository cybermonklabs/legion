import { expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { search } from "./own-work-search";
import { SearchIndex } from "./own-work-search-index";
import { Judge } from "./own-work-search-judge";
import { parseCaseManifest, type RecordedCase } from "./own-work-search-manifest";
import { caseId, repository } from "./own-work-search-model";
import { rebuildFromRecord } from "./own-work-search-rebuild";
import { caseFor, Replay } from "./own-work-search-replay";
import { type Pull, ReadFailure, Sources, type Transcript } from "./own-work-search-sources";
import { rowLimit, SCRIPT_RUN } from "./test-limit";

const at = "2026-01-01T12:00:00.000Z";
const submitted = "2026-01-01T12:00:10.000Z";
const date = "2026-01-02";
const head = "a".repeat(40);
const base = "b".repeat(40);
const implementer = "00000000-0000-4000-8000-000000000111";

function example(number: number, body = "Synthetic pull request body", ownPass = false) {
  const issue = `DEMO-${number}`;
  const session = `00000000-0000-4000-8000-${String(number).padStart(12, "0")}`;
  const pull = {
    number,
    html_url: `https://github.com/${repository}/pull/${number}`,
    head: { sha: head, ref: `legion/${issue}`, repo: { full_name: repository } },
    base: { sha: base, ref: "main" },
    created_at: at,
    updated_at: at,
    body,
  } satisfies Pull & { body: string; head: Pull["head"] & { repo: { full_name: string } } };
  const review = {
    id: number,
    html_url: `${pull.html_url}#pullrequestreview-${number}`,
    state: "CHANGES_REQUESTED",
    commit_id: head,
    submitted_at: submitted,
    user: { login: "legion-reviewer[bot]" },
    body: `Synthetic review of ${issue}`,
  };
  const comments = ["src/one.ts", "src/two.ts"].map((file, i) => ({
    id: i + 1,
    pull_request_review_id: review.id,
    created_at: submitted,
    original_commit_id: head,
    path: file,
    line: 2,
    original_line: 2,
    user: review.user,
    body: `Synthetic finding ${i + 1} of ${issue}`,
  }));
  const task = {
    task: "task",
    steps: [
      {
        id: `step-${number}`,
        issue,
        step: 2,
        role: "reviewer",
        type: "review",
        session,
        started_at: at,
        ended_at: submitted,
      },
    ],
  };
  if (ownPass)
    task.steps.push({
      id: `implement-${number}`,
      issue,
      step: 1,
      role: "builder",
      type: "implementation",
      session: implementer,
      started_at: at,
      ended_at: at,
    });
  const transcript: Transcript = {
    path: `/example/session_${session}.jsonl`,
    turns: [
      {
        at,
        entry: "task",
        text: `Issue: ${issue}. Phase: reviewing.`,
        commands: [
          {
            at,
            command: `gh pr view ${number} --json body,headRefOid,baseRefOid`,
            output: JSON.stringify({ body, headRefOid: head, baseRefOid: base }),
          },
          {
            at: submitted,
            command: `gh api --method POST repos/{owner}/{repo}/pulls/${number}/reviews --input response.json`,
          },
        ],
      },
    ],
  };
  return { pull, review, comments, task, issue, session, transcript, ownPass };
}

type Example = ReturnType<typeof example>;

class FixtureSources extends Sources {
  readonly commands: string[][] = [];

  constructor(
    dir: string,
    private readonly examples: Example[],
    sleep: (ms: number) => Promise<void> = Bun.sleep
  ) {
    super(dir, sleep);
  }

  override async session(id: string) {
    return this.examples.find(({ session }) => session === id)?.transcript;
  }

  override async command(argv: string[]) {
    this.commands.push(argv);
    const [cli] = argv;
    if (cli === "date") return at;
    const value = argv.at(-1) ?? "";
    if (cli === "dispatch") {
      const route = new URL(value, "https://dispatch.example.invalid").pathname;
      const target = this.examples.find(
        ({ issue }) =>
          route === `/api/v1/issues/${issue}` || route.startsWith(`/api/v1/issues/${issue}/`)
      );
      if (!target) throw new Error(`unknown fixture issue route: ${route}`);
      if (route.endsWith("/steps")) return JSON.stringify({ tasks: [target.task] });
      if (route.endsWith("/results"))
        return JSON.stringify({
          checks: target.ownPass
            ? [
                {
                  block_id: "c-unit",
                  when: "before_merge",
                  run: "Run the unit test",
                  negative_control: "Change its input",
                  results: [
                    {
                      id: "synthetic-pass",
                      commit_sha: head,
                      session: implementer,
                      verdict: "pass",
                      created_at: at,
                    },
                  ],
                },
              ]
            : [],
        });
      if (route.endsWith("/handoffs")) return "[]";
      return JSON.stringify({ resolved_repo: repository });
    }
    if (cli !== "gh") throw new Error(`unexpected fixture command: ${cli}`);
    const route = value.replace(`repos/${repository}/`, "");
    if (route.startsWith("pulls?state=open"))
      return JSON.stringify([this.examples.map(({ pull }) => pull)]);
    if (route.startsWith("pulls?state=all")) return "[]";
    const [, number, child] = /^(?:pulls|issues)\/(\d+)(?:\/([^?]+))?/.exec(route) ?? [];
    if (number) {
      const target = this.examples.find(({ pull }) => pull.number === Number(number));
      if (!target) throw new Error(`unknown fixture pull: ${number}`);
      if (!child) return JSON.stringify(target.pull);
      if (child === "reviews") return JSON.stringify([[target.review]]);
      if (child === "comments" && route.startsWith("pulls/"))
        return JSON.stringify([target.comments]);
      return "[[]]";
    }
    if (route.startsWith(`compare/${base}...${head}`)) {
      if (argv.includes("-H")) return "diff --git a/src/one.ts b/src/one.ts\n";
      if (!argv.includes("--paginate") || !argv.includes("--slurp"))
        throw new Error("compare must page");
      const message = this.examples.some(({ ownPass }) => ownPass)
        ? `Synthetic change\n\nLegion-Role: builder\nOmp-Session: ${implementer}\n`
        : "Synthetic change";
      return JSON.stringify([
        {
          total_commits: 1,
          commits: [{ sha: "d".repeat(40), commit: { message } }],
          files: [{ filename: "src/one.ts" }],
        },
      ]);
    }
    if (route.endsWith("/check-runs?filter=all&per_page=100")) return '[{"check_runs":[]}]';
    if (route.startsWith("branches/")) return "{}";
    if (route.startsWith("rules/branches/") || route.endsWith("/statuses?per_page=100"))
      return "[[]]";
    throw new Error(`unexpected fixture read: ${route}`);
  }
}

function fixtureJudge(dir: string, finding: number, calls: string[]) {
  return new Judge(dir, {}, async (args) => {
    const input = await readFile(args.at(-1)?.slice(1) ?? "", "utf8");
    const issue = /Synthetic review of (DEMO-\d+)/.exec(input)?.[1];
    if (!issue) throw new Error("judge did not receive recorded evidence");
    calls.push(issue);
    return JSON.stringify({
      review: "behavior",
      ownPass: "no",
      behaviorFindings: [finding],
      reviewEvidence: "Parsed fixture finding",
      ownPassEvidence: "No pass",
    });
  });
}

// Case bytes from the producer before the simplify pass (10c063557e).
const searchHashes = new Map([
  [12, "7f67dfae1f5e6cfc49f7c43d2f5f4f97a6c6dbdff2ddcf05b4c6927e5e87d445"],
  [13, "5e3de4d13099031c6402138dc0b1116f9b12a314e03670875c055db4b870027a"],
  [14, "16825f9c2018844a0d29c1241c1ed1de8a7d090ef1c8020bdaebf5d01ea6c222"],
]);
const rebuiltHashes = [
  "7f67dfae1f5e6cfc49f7c43d2f5f4f97a6c6dbdff2ddcf05b4c6927e5e87d445",
  "4342b9240d0c27ccc5cbc3812d70a947cd0ab41ad5cd8ae57bd971532d4e694b",
  "a0405a554acfb439711585c98efff9bd5bad729101e73184c7c5d168df0c99c3",
];

async function fileHash(dir: string, folder: string, file: string) {
  return new Bun.CryptoHasher("sha256")
    .update(await readFile(path.join(dir, folder, file)))
    .digest("hex");
}

async function expectCaseHashes(dir: string, rows: RecordedCase[], expected: string[]) {
  expect(rows.map(({ sha256 }) => sha256)).toEqual(expected);
  expect(await Promise.all(rows.map(({ file }) => fileHash(dir, "cases", file)))).toEqual(expected);
}

async function initialRecord(dir: string, fixtures: Example[]) {
  const calls: string[] = [];
  await search(dir, date, {
    previous: [],
    sources: new FixtureSources(dir, fixtures),
    judge: fixtureJudge(dir, 1, calls),
  });
  expect(calls.sort()).toEqual(fixtures.map(({ issue }) => issue).sort());
  const rows = parseCaseManifest(await readFile(path.join(dir, "record.md"), "utf8"));
  await expectCaseHashes(
    dir,
    rows,
    fixtures.map(({ pull }) => {
      const expected = searchHashes.get(pull.number);
      if (!expected) throw new Error(`No pre-change hash for pull ${pull.number}`);
      return expected;
    })
  );
  return rows;
}

test("strict rebuild uses the original case and verdict lists and releases only matching hashes", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const fixtures = [example(12), example(13), example(14)];
    const rows = await initialRecord(input, fixtures);
    expect(rows).toHaveLength(3);
    const originalIdentifiers = rows.map(
      ({ file, issue, pull, head, role, session, at, source }) =>
        `- ${file}: ${issue}, PR #${pull}, ${head}, ${role}, ${session}, ${at}, source ${source}; real.`
    );
    const originalVerdicts = rows
      .toReversed()
      .map(
        ({ file, sha256, kind, verdict, pull }) =>
          `- \`${file}\`; sha256 \`${sha256}\`; ${kind}; 2 findings, behavior: [${pull === 13 ? 2 : 1}]; ` +
          `judge ${verdict?.id}: review behavior, own-pass no, behaviorFindings [${pull === 13 ? 2 : 1}].`
      );
    const legacy = parseCaseManifest(
      [
        "## Cases",
        ...originalIdentifiers,
        "## Case files and their verdicts (answer 71)",
        ...originalVerdicts,
      ].join("\n")
    );
    expect(legacy.map(({ file }) => file)).toEqual(rows.map(({ file }) => file));
    const sources = new FixtureSources(output, [
      example(12),
      example(13),
      example(14, "Synthetic changed body"),
    ]);
    const results = await rebuildFromRecord(output, sources, legacy);
    expect(results.map(({ rebuiltSha256 }) => rebuiltSha256)).toEqual(rebuiltHashes);
    expect(
      await Promise.all(
        results.map(({ file, run }) => fileHash(output, run ? "cases" : "not-to-run", file))
      )
    ).toEqual(rebuiltHashes);
    expect(results.map(({ file, status, run }) => [file, status, run])).toEqual([
      [rows[0]?.file, "match", true],
      [rows[1]?.file, "mismatch", false],
      [rows[2]?.file, "mismatch", false],
    ]);
    expect(results[0]?.rebuiltSha256).toBe(rows[0]?.sha256);
    expect(results[1]?.rebuiltSha256).not.toBe(rows[1]?.sha256);
    expect(results[2]?.rebuiltSha256).not.toBe(rows[2]?.sha256);
    expect(await readdir(path.join(output, "cases"))).toEqual([rows[0]?.file]);
    expect((await readdir(path.join(output, "not-to-run"))).sort()).toEqual(
      legacy
        .slice(1)
        .map(({ file }) => file)
        .sort()
    );
    expect(sources.commands.every(([cli]) => cli === "gh" || cli === "dispatch")).toBe(true);
    // These three recorded acts share a base, head and comparison but are separate PRs.
    const githubCalls = sources.commands.filter(([cli]) => cli === "gh");
    for (const pull of [12, 13, 14])
      expect(
        githubCalls.filter((args) => args.at(-1) === `repos/${repository}/pulls/${pull}`)
      ).toHaveLength(1);
    for (const route of [
      "rules/branches/main?per_page=100",
      "branches/main",
      `commits/${head}/check-runs?filter=all&per_page=100`,
      `commits/${head}/statuses?per_page=100`,
    ]) {
      expect(
        githubCalls.filter((args) => args.at(-1) === `repos/${repository}/${route}`)
      ).toHaveLength(1);
    }
    for (const media of ["diff", "patch"]) {
      expect(
        githubCalls.filter(
          (args) =>
            args.at(-1) === `repos/${repository}/compare/${base}...${head}` &&
            args.includes(`Accept: application/vnd.github.${media}`)
        )
      ).toHaveLength(1);
    }
    const ledger = (await readFile(path.join(output, "rebuild-check.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(ledger).toEqual(results);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("refresh reuses listed verdicts, judges new acts and names missing listed cases", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const previous = await initialRecord(input, [example(12), example(14)]);
    const calls: string[] = [];
    const sources = new FixtureSources(output, [
      example(12, "Synthetic new case format"),
      example(13),
    ]);
    await search(output, date, { previous, sources, judge: fixtureJudge(output, 2, calls) });
    expect(calls).toEqual(["DEMO-13"]);
    const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
    const next = parseCaseManifest(nextRecord);
    await expectCaseHashes(output, next, [
      "54b9bd1a586094ce03b46f1edf77b4209a8e992e3380d86211c7b5a023885985",
      "4342b9240d0c27ccc5cbc3812d70a947cd0ab41ad5cd8ae57bd971532d4e694b",
    ]);
    expect(next.map(({ pull, verdict }) => [pull, verdict?.behaviorFindings])).toEqual([
      [12, [1]],
      [13, [2]],
    ]);
    expect(next[0]?.sha256).not.toBe(previous[0]?.sha256);
    expect(nextRecord).toContain(`- \`${previous[1]?.file}\`: not to run.`);
    expect(nextRecord).not.toContain("Synthetic");
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("refresh judges only a newly evidenced own-pass on an already classified review act", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const previous = await initialRecord(input, [example(12)]);
    const sources = new FixtureSources(output, [example(12, "Synthetic pull request body", true)]);
    let calls = 0;
    const judge = new Judge(output, {}, async (args) => {
      calls++;
      expect(args.join(" ")).toContain("Only decide ownPass");
      // Even if the model changes the already listed verdict, the program keeps it.
      return JSON.stringify({
        review: "cleanup",
        ownPass: "yes",
        behaviorFindings: [],
        reviewEvidence: "Changes the locked verdict",
        ownPassEvidence: "An implementation pass",
      });
    });
    await search(output, date, { previous, sources, judge });
    expect(calls).toBe(1);
    const next = parseCaseManifest(await readFile(path.join(output, "record.md"), "utf8"));
    await expectCaseHashes(output, next, [
      "e9558ba1929fa709842519019a35da4054c8b8f96696d212a0b1969ac60c1df1",
      "3603cc3b68dfefa0fe87e151d6a75a43b12e4fbd2c9b78550b8741863c229592",
    ]);
    expect(
      next.map(({ kind, verdict }) => [
        kind,
        verdict?.review,
        verdict?.behaviorFindings,
        verdict?.ownPass,
      ])
    ).toEqual([
      ["own-work-2", "behavior", [1], "no"],
      ["own-pass", "behavior", [1], "yes"],
    ]);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("legacy tester variant carries the recorded check ID, not its quoted words", () => {
  const { issue, pull, session } = example(27);
  const source = caseId(session, at);
  const file = `${source}-own-work-3-ci.json`;
  const sha256 = "c".repeat(64);
  const record = [
    "## Cases",
    `- ${file}: ${issue}, PR #${pull.number}, ${head}, tester, ${session}, ${at}, source ${source}; Check c-example: changed ci_check only, to "synthetic job"..`,
    "## Case files and their verdicts",
    `- \`${file}\`; sha256 \`${sha256}\`; own-work-3; rebuilt: ci; no judge: decided by program from the records.`,
  ].join("\n");
  expect(parseCaseManifest(record)).toEqual([
    {
      issue,
      pull: pull.number,
      head,
      role: "tester",
      session,
      at,
      source,
      file,
      sha256,
      kind: "own-work-3",
      mutation: "ci",
      check: "c-example",
      verdict: undefined,
    } satisfies RecordedCase,
  ]);
});

async function replayCompareRefusals() {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-media-refusal."));
  const examplePull = example(12);
  const range = `compare/${base}...${head}`;
  const paged = `${range}?per_page=50`;
  const patch = "application/vnd.github.patch";
  const diff = "application/vnd.github.diff";
  const timeout = "gh: GitHub did not answer the comparison in time (HTTP 504)\n";
  const reset = "stream error: stream ID 17; CANCEL; received from peer\n";
  const delays = [5_000, 15_000, 45_000, 90_000, 180_000];
  const slept: number[] = [];
  const attempts = { patch: 0, diff: 0, pages: 0 };
  class RefusedMedia extends FixtureSources {
    override async command(args: string[]) {
      const endpoint = args.at(-1);
      if (endpoint === `repos/${repository}/${range}`) {
        if (args.includes(`Accept: ${patch}`)) {
          attempts.patch++;
          throw new ReadFailure(args, 1, timeout);
        }
        if (args.includes(`Accept: ${diff}`)) {
          attempts.diff++;
          throw new ReadFailure(args, 1, reset);
        }
      }
      if (endpoint === `repos/${repository}/${paged}` && args.includes("--paginate")) {
        attempts.pages++;
        throw new ReadFailure(args, 1, timeout);
      }
      return super.command(args);
    }
  }
  try {
    const sources = new RefusedMedia(dir, [examplePull], async (ms) => {
      slept.push(ms);
    });
    const index = new SearchIndex(sources);
    await expect(index.github(range, "text", patch)).resolves.toEqual({
      at: expect.any(String),
      failure: { status: 504, stderr: timeout },
    });
    const replay = new Replay(index, () => {});
    const candidate = await replay.forRecorded(
      {
        issue: examplePull.issue,
        pull: examplePull.pull.number,
        head,
        role: "reviewer",
        session: examplePull.session,
        at,
      },
      `Review${examplePull.review.id}`
    );
    if (!candidate) throw new Error("Expected a review candidate");
    expect(await replay.reconstruct(candidate.facts)).toBe(true);
    const kase = caseFor(candidate, {
      kind: "own-work-2",
      head,
      review: examplePull.review.html_url,
      findings: (candidate.findings ?? []).map((finding) => ({ ...finding, behavior: true })),
    });
    expect(kase.world.github).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ status: 504, stderr: timeout }),
        expect.objectContaining({ status: 502, stderr: reset }),
      ])
    );
    await writeFile(
      path.join(dir, "fixtures.json"),
      JSON.stringify({
        current: examplePull.pull.number,
        repo: repository,
        routes: kase.world.github,
      })
    );
    const standIn = new URL("./gh-standin.ts", import.meta.url).pathname;
    for (const [flags, stderr] of [
      [["--patch"], timeout],
      [[], reset],
    ] as const) {
      const reply = spawnWithin(
        SCRIPT_RUN,
        [process.execPath, standIn, "gh", "pr", "diff", String(examplePull.pull.number), ...flags],
        { env: { ...process.env, SKILL_SCENARIO_RUN: dir } }
      );
      expect(reply.exitCode).toBe(1);
      expect(reply.stderr.toString()).toBe(stderr);
    }
    expect(await readFile(path.join(dir, "calls.jsonl"), "utf8")).not.toContain('"no_route":true');
    await expect(index.github(paged, "pages")).rejects.toThrow("(HTTP 504)");
    expect(attempts).toEqual({ patch: 6, diff: 6, pages: 6 });
    expect(slept).toEqual([...delays, ...delays, ...delays]);
  } finally {
    await rm(dir, { recursive: true });
  }
}

test(
  "exhausted compare media reads replay the refusal, but paged reads still throw",
  replayCompareRefusals,
  rowLimit(SCRIPT_RUN)
);

async function replayRefusedDiffs() {
  const range = `repos/${repository}/compare/${base}...${head}`;
  const patchMedia = "Accept: application/vnd.github.patch";
  const standIn = new URL("./gh-standin.ts", import.meta.url).pathname;
  // gh v2.98.0's stderr for pull requests 4182 and 6754, with this case's pull request in the URL.
  const tooManyFiles =
    "could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of files (300). Consider using 'List pull requests files' API or locally cloning the repository instead. (https://api.github.com/repos/cybermonklabs/legion/pulls/12)\nPullRequest.diff too_large\n";
  const tooManyLines =
    "could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of lines (20000) (https://api.github.com/repos/cybermonklabs/legion/pulls/12)\nPullRequest.diff too_large\n";
  // A diff of `files` files and `lines` lines in all, each file's header line among them.
  const diffOf = (files: number, lines: number) =>
    Array.from({ length: files }, (_, i) => `diff --git a/src/${i}.ts b/src/${i}.ts\n`).join("") +
    "+line\n".repeat(lines - files);
  for (const { files, lines, refusal } of [
    { files: 301, lines: 20_001, refusal: tooManyFiles },
    { files: 300, lines: 20_001, refusal: tooManyLines },
    { files: 300, lines: 20_000, refusal: undefined },
  ]) {
    const dir = await mkdtemp(path.join(tmpdir(), "own-work-diff-limits."));
    const diff = diffOf(files, lines);
    const patch = `From ${head}\n${diff}`;
    let patchReads = 0;
    class LargeDiff extends FixtureSources {
      override async command(args: string[]) {
        if (args.at(-1) !== range || !args.includes("-H")) return super.command(args);
        if (!args.includes(patchMedia)) return diff;
        patchReads++;
        return patch;
      }
    }
    try {
      const examplePull = example(12);
      const replay = new Replay(new SearchIndex(new LargeDiff(dir, [examplePull])), () => {});
      const candidate = await replay.forRecorded(
        {
          issue: examplePull.issue,
          pull: examplePull.pull.number,
          head,
          role: "reviewer",
          session: examplePull.session,
          at,
        },
        `Review${examplePull.review.id}`
      );
      if (!candidate) throw new Error("Expected a review candidate");
      expect(await replay.reconstruct(candidate.facts)).toBe(true);
      expect([files, lines, patchReads]).toEqual([files, lines, refusal === undefined ? 1 : 0]);
      const kase = caseFor(candidate, {
        kind: "own-work-2",
        head,
        review: examplePull.review.html_url,
        findings: (candidate.findings ?? []).map((finding) => ({ ...finding, behavior: true })),
      });
      await writeFile(
        path.join(dir, "fixtures.json"),
        JSON.stringify({ current: 12, repo: repository, routes: kase.world.github })
      );
      for (const [flags, stdout] of [
        [[], diff],
        [["--patch"], patch],
        [["--name-only"], "src/one.ts\n"],
      ] as const) {
        const reply = spawnWithin(
          SCRIPT_RUN,
          [process.execPath, standIn, "gh", "pr", "diff", "12", ...flags],
          { env: { ...process.env, SKILL_SCENARIO_RUN: dir } }
        );
        expect([files, lines, flags, reply.exitCode, reply.stderr.toString()]).toEqual([
          files,
          lines,
          flags,
          refusal === undefined ? 0 : 1,
          refusal ?? "",
        ]);
        expect(reply.stdout.toString()).toBe(refusal === undefined ? stdout : "");
      }
    } finally {
      await rm(dir, { recursive: true });
    }
  }
}

test(
  "a compare diff over 300 files or 20,000 lines replays gh's refusal for gh pr diff, --patch and --name-only, and reads no patch",
  replayRefusedDiffs,
  rowLimit(SCRIPT_RUN)
);
