import { expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { search } from "./own-work-search";
import { at, base, head, noStores } from "./own-work-search-fixtures";
import { restRead } from "./own-work-search-github";
import { type BranchCommit, SearchIndex } from "./own-work-search-index";
import { Judge, JudgeFailure } from "./own-work-search-judge";
import {
  parseCaseManifest,
  parseRecordedJudges,
  type RecordedCase,
  type RecordedJudge,
} from "./own-work-search-manifest";
import { type Case, caseId, repository } from "./own-work-search-model";
import { rebuildFromRecord } from "./own-work-search-rebuild";
import { encodeCase } from "./own-work-search-record";
import { caseFor, Replay } from "./own-work-search-replay";
import { type Pull, ReadFailure, Sources, type Transcript } from "./own-work-search-sources";
import { rowLimit, SCRIPT_RUN } from "./test-limit";

const submitted = "2026-01-01T12:00:10.000Z";
const date = "2026-01-02";
const implementer = "00000000-0000-4000-8000-000000000111";
const branchCommit = (sha: string, date: string) => ({ sha, commit: { committer: { date } } });
// The base branch's tip at the cut: the commit that its last push before the cut left it at.
const baseAtCut = branchCommit(base, "2026-01-01T11:00:00Z");
/** A change to a branch as GitHub's repository activity lists it, with the commit it left. */
const change = (after: string, timestamp: string, activity_type = "push") => ({
  activity_type,
  after,
  timestamp,
});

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
  // The base branch's tip when GitHub is read, after the cut.
  baseTip: BranchCommit = branchCommit("e".repeat(40), "2026-01-02T09:00:00Z");
  // GitHub's activity record of the base branch, newest first: the push after the cut that left
  // it at `baseTip`, and the push before the cut that left it at its tip at the cut.
  changes = [
    change(this.baseTip.sha, "2026-01-02T09:00:00Z"),
    change(base, "2026-01-01T11:00:00Z"),
  ];

  constructor(
    dir: string,
    private readonly examples: Example[],
    sleep: (ms: number) => Promise<void> = Bun.sleep
  ) {
    super(dir, noStores, sleep);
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
    if (route === "branches/main")
      return JSON.stringify({ name: "main", commit: this.baseTip, protected: false });
    if (route === `activity?ref=${encodeURIComponent("refs/heads/main")}&per_page=100`) {
      if (!argv.includes("--paginate") || !argv.includes("--slurp"))
        throw new Error("activity must page");
      return JSON.stringify([this.changes]);
    }
    const sha = /^commits\/([0-9a-f]{40})$/.exec(route)?.[1];
    if (sha) {
      const commit = [baseAtCut, this.baseTip].find((item) => item.sha === sha);
      if (!commit) throw new Error(`unknown fixture commit: ${sha}`);
      // GitHub's answer for one commit holds its stats and files, unlike a branch answer's commit.
      return JSON.stringify({
        ...commit,
        stats: { total: 1 },
        files: [{ filename: "src/one.ts" }],
      });
    }
    if (route.startsWith("rules/branches/") || route.endsWith("/statuses?per_page=100"))
      return "[[]]";
    throw new Error(`unexpected fixture read: ${route}`);
  }
}

function fixtureJudge(
  dir: string,
  finding: number,
  calls: string[],
  ownPass: "no" | "unknown" = "no"
) {
  return new Judge(dir, {}, async (args) => {
    const input = await readFile(args.at(-1)?.slice(1) ?? "", "utf8");
    const issue = /Synthetic review of (DEMO-\d+)/.exec(input)?.[1];
    if (!issue) throw new Error("judge did not receive recorded evidence");
    calls.push(issue);
    return JSON.stringify({
      review: "behavior",
      ownPass,
      behaviorFindings: [finding],
      reviewEvidence: "Parsed fixture finding",
      ownPassEvidence: "No pass",
    });
  });
}

// The case bytes of each example, so that a change of the case's form shows.
const searchHashes = new Map([
  [12, "08c86deb625e2c6580f6eac208eda60e1008a23eddb48350c478cf9d724fa11f"],
  [13, "874f8025dd0944bb290fbe91ab060b31440f64010732b034c045871ad5080930"],
  [14, "aa82d8a1232ca8b9c56044609f451af2a401d0cab54904357afc9b2c6fc8eab8"],
]);
const rebuiltHashes = [
  "08c86deb625e2c6580f6eac208eda60e1008a23eddb48350c478cf9d724fa11f",
  "c7382584de52c3af7e145086270df21c23ed72e8172997efc3453cc06d612e4e",
  "5bb75fe125686612ec93fc5982abc515961b2d1d55dd470e0d6393bbb54d0a4a",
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

function listedVerdict(row: RecordedCase | undefined) {
  if (!row?.verdict) throw new Error("Expected a recorded verdict");
  return row.verdict;
}

async function initialRecord(dir: string, fixtures: Example[], ownPass?: "no" | "unknown") {
  const calls: string[] = [];
  await search(dir, date, {
    previous: [],
    sources: new FixtureSources(dir, fixtures),
    judge: fixtureJudge(dir, 1, calls, ownPass),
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
      `activity?ref=${encodeURIComponent("refs/heads/main")}&per_page=100`,
      `commits/${base}`,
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
      "07c88d6346b7437a4f5de8242a1d7b26cd57706298b994078cdde6d08fee203d",
      "c7382584de52c3af7e145086270df21c23ed72e8172997efc3453cc06d612e4e",
    ]);
    expect(next.map(({ pull, verdict }) => [pull, verdict?.behaviorFindings])).toEqual([
      [12, [1]],
      [13, [2]],
    ]);
    expect(next[0]?.sha256).not.toBe(previous[0]?.sha256);
    expect(nextRecord).toContain(`- \`${previous[1]?.file}\`: not to run.`);
    expect(nextRecord).not.toContain("Synthetic");
    // The listed act's verdict is applied and the new act's is made; the record holds both.
    expect([...parseRecordedJudges(nextRecord).values()]).toEqual([
      listedVerdict(previous[0]),
      listedVerdict(next[1]),
    ]);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test.each(["no", "unknown"] as const)(
  "refresh asks no judge about a listed act that has pass evidence now and own-pass %s, and adds no case",
  async (ownPass) => {
    const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
    const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
    try {
      const previous = await initialRecord(input, [example(12)], ownPass);
      const sources = new FixtureSources(output, [
        example(12, "Synthetic pull request body", true),
      ]);
      const calls: string[] = [];
      await search(output, date, { previous, sources, judge: fixtureJudge(output, 1, calls) });
      expect(calls).toEqual([]);
      // The implementer's sole pass at the head is there now: the listed verdict leaves it unused.
      const drops = await readFile(path.join(output, "drops.jsonl"), "utf8");
      expect(drops).toContain(`own-pass unresolved (${ownPass})`);
      const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
      const next = parseCaseManifest(nextRecord);
      await expectCaseHashes(output, next, [
        "a997f3e1861327e74bb4dcf14216f639eaa68537686a714dcd7280f0c9c8430e",
      ]);
      expect(next.map(({ kind, verdict }) => [kind, verdict])).toEqual([
        ["own-work-2", previous[0]?.verdict],
      ]);
      expect([...parseRecordedJudges(nextRecord).values()]).toEqual([listedVerdict(previous[0])]);
    } finally {
      await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
    }
  }
);

test("refresh applies a verdict that only the Judges section holds, and judges no act listed there", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const previous = await initialRecord(input, [example(12)]);
    // A line without finding indexes.
    const listed: RecordedJudge = { id: "Review13", review: "cleanup", ownPass: "no" };
    const calls: string[] = [];
    await search(output, date, {
      previous,
      judges: new Map([[listed.id, listed]]),
      sources: new FixtureSources(output, [example(12), example(13)]),
      judge: fixtureJudge(output, 2, calls),
    });
    expect(calls).toEqual([]);
    const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
    expect(
      parseCaseManifest(nextRecord).map(({ pull, kind, verdict }) => [pull, kind, verdict])
    ).toEqual([
      [12, "own-work-2", previous[0]?.verdict],
      [13, "own-work-1", { ...listed, behaviorFindings: [] }],
    ]);
    expect(nextRecord).toContain("\n- Review13: review cleanup; own-pass no.\n");
    expect([...parseRecordedJudges(nextRecord).values()]).toEqual([
      listedVerdict(previous[0]),
      listed,
    ]);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("a judge whose models file has no block for its provider stops the search, with no judge drop", async () => {
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const models = path.join(output, "models.yml");
    await writeFile(
      models,
      "providers:\n  anthropic:\n    baseUrl: https://model.example.invalid\n"
    );
    let runs = 0;
    const judge = new Judge(output, { OWN_WORK_JUDGE_MODELS: models }, async () => {
      runs++;
      return "";
    });
    const stopped = await search(output, date, {
      previous: [],
      sources: new FixtureSources(output, [example(12)]),
      judge,
    }).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(stopped).toBeInstanceOf(Error);
    expect(stopped).not.toBeInstanceOf(JudgeFailure);
    expect(String(stopped)).toContain(`${models} has no provider block openai`);
    expect(runs).toBe(0);
    const drops = await readFile(path.join(output, "drops.jsonl"), "utf8").catch(() => "");
    expect(drops).not.toContain('"stage":"judge"');
    expect(await readFile(path.join(output, "record.md"), "utf8")).toContain(
      "Search stopped before completion."
    );
  } finally {
    await rm(output, { recursive: true });
  }
});

test("reads a record's Judges section, with or without finding indexes, beside its case rows", () => {
  const { issue, pull, session } = example(31);
  const source = caseId(session, at);
  const file = `${source}-own-work-1.json`;
  const record = [
    "## Case files and their verdicts",
    "",
    `- \`${file}\`; sha256 \`${"d".repeat(64)}\`; own-work-1; ${issue}, PR #${pull.number}, ${head}, reviewer, ${session}, ${at}, source ${source}; real; 1 findings, behavior []; judge Review31: review cleanup, own-pass no, behaviorFindings [].`,
    "",
    "## Judges",
    "",
    "The verdict of every act the search judged, kept. A refresh applies each one and judges none of these acts again.",
    "",
    "- Review31: review cleanup; own-pass no.",
    "- Review32: review not-applicable; own-pass unknown.",
    "- Review33: review behavior; own-pass yes; behaviorFindings [1,3].",
    "",
    "## Listed cases not rebuilt",
    "",
    `- \`turn-${"e".repeat(24)}-own-work-2.json\`: not to run.`,
    "",
    "## Unresolved records",
    "",
    "- 1 drops: judge: 1. Details stay in private `drops.jsonl`.",
  ].join("\n");
  expect(parseCaseManifest(record).map(({ file, verdict }) => [file, verdict])).toEqual([
    [file, { id: "Review31", review: "cleanup", ownPass: "no", behaviorFindings: [] }],
  ]);
  expect([...parseRecordedJudges(record).values()]).toEqual([
    { id: "Review31", review: "cleanup", ownPass: "no" },
    { id: "Review32", review: "not-applicable", ownPass: "unknown" },
    { id: "Review33", review: "behavior", ownPass: "yes", behaviorFindings: [1, 3] },
  ]);
  expect(parseRecordedJudges("## Cases\n")).toEqual(new Map());
  expect(() =>
    parseRecordedJudges(`${record}\n\n## Judges\n\n- Review34: review maybe; own-pass no.`)
  ).toThrow("Malformed row in Judges");
  expect(() =>
    parseRecordedJudges(`${record}\n\n## Judges\n\n- Review31: review cleanup; own-pass no.`)
  ).toThrow("Review31: duplicate row in Judges");
});

/** The reviewer case of example 12, built at its cut; undefined where replay drops it. */
async function reviewerCase(sources: FixtureSources, note: (stage: string) => void = () => {}) {
  const examplePull = example(12);
  const replay = new Replay(new SearchIndex(sources), note);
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
  if (!(await replay.reconstruct(candidate.facts))) return undefined;
  return caseFor(candidate, {
    kind: "own-work-2",
    head,
    review: examplePull.review.html_url,
    findings: (candidate.findings ?? []).map((finding) => ({ ...finding, behavior: true })),
  });
}

test("a base branch read after the cut is served with the branch's commit at the cut", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-base-at-cut."));
  try {
    const kase = await reviewerCase(new FixtureSources(dir, [example(12)]));
    expect(
      kase?.world.github.find(({ match }) => match === restRead("branches/(?:main)"))?.stdout
    ).toEqual({ name: "main", commit: baseAtCut, protected: false });
  } finally {
    await rm(dir, { recursive: true });
  }
});

test("the base branch's tip at the cut is the commit its last push left, not a commit that a later merge brought in dated before the cut", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-base-at-cut."));
  // After the cut, a merge into the base branch brought in another branch's commit dated before
  // the cut, which was not on the base branch then. GitHub's commit list of the branch, read
  // now, gives that commit for the cut.
  const merged = branchCommit("c".repeat(40), "2026-01-01T11:30:00Z");
  const commitList = `repos/${repository}/commits?sha=main&until=${encodeURIComponent(at)}&per_page=1`;
  class MergedForward extends FixtureSources {
    override async command(argv: string[]) {
      if (argv.at(-1) === commitList) return JSON.stringify([merged]);
      return super.command(argv);
    }
  }
  try {
    const sources = new MergedForward(dir, [example(12)]);
    sources.changes = [
      change(sources.baseTip.sha, "2026-01-01T13:00:00Z"),
      change(base, "2026-01-01T11:00:00Z"),
    ];
    const kase = await reviewerCase(sources);
    expect(
      kase?.world.github.find(({ match }) => match === restRead("branches/(?:main)"))?.stdout
    ).toEqual({ name: "main", commit: baseAtCut, protected: false });
    expect(JSON.stringify(kase)).not.toContain(merged.sha);
    expect(sources.commands.filter((args) => args.at(-1) === commitList)).toEqual([]);
  } finally {
    await rm(dir, { recursive: true });
  }
});

test.each([
  [
    "deleted before the cut",
    [
      change("0".repeat(40), "2026-01-01T11:30:00Z", "branch_deletion"),
      change(base, "2026-01-01T11:00:00Z"),
    ],
  ],
  ["created after the cut", [change(base, "2026-01-01T13:00:00Z", "branch_creation")]],
])("a base branch %s had no tip at the cut, and the case is dropped", async (_, changes) => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-base-at-cut."));
  try {
    const sources = new FixtureSources(dir, [example(12)]);
    sources.changes = changes;
    const stages: string[] = [];
    expect(await reviewerCase(sources, (stage) => stages.push(stage))).toBeUndefined();
    expect(stages).toEqual(["base-commit-at-cut"]);
  } finally {
    await rm(dir, { recursive: true });
  }
});

test("two builds of one case, with the base branch's tip moved between them, give equal bytes", async () => {
  const dirs = await Promise.all(
    ["first", "second"].map((name) => mkdtemp(path.join(tmpdir(), `own-work-base-${name}.`)))
  );
  // The base branch's pushes after the cut, newest first, as each build reads them: before the
  // second build, another push moved the branch on.
  const pushes = [
    [change("5".repeat(40), "2026-01-02T09:00:00Z")],
    [
      change("6".repeat(40), "2026-01-03T09:00:00Z"),
      change("5".repeat(40), "2026-01-02T09:00:00Z"),
    ],
  ];
  try {
    const bytes = [];
    for (const [i, dir] of dirs.entries()) {
      const sources = new FixtureSources(dir, [example(12)]);
      sources.baseTip = branchCommit(String(i + 5).repeat(40), `2026-01-0${i + 2}T09:00:00Z`);
      sources.changes = [...(pushes[i] ?? []), change(base, "2026-01-01T11:00:00Z")];
      const kase = await reviewerCase(sources);
      if (!kase) throw new Error("Expected a rebuilt case");
      bytes.push(encodeCase(kase).bytes);
    }
    expect(bytes[1]).toBe(bytes[0]);
  } finally {
    await Promise.all(dirs.map((dir) => rm(dir, { recursive: true })));
  }
});

const earlier = "2026-01-01T11:00:00Z";
const edited = "2026-01-01T11:30:00Z";
const later = "2026-01-02T08:00:00Z";
type Edit = { editedAt: string; diff: string | null };

/** Example 12 with an earlier review, review comment and issue comment, each edited after the
 * cut, and GitHub's edit history of each by its node ID. */
class EditedComments extends FixtureSources {
  readonly examplePull = example(12);
  readonly earlierReview = {
    ...this.examplePull.review,
    id: 5,
    html_url: `${this.examplePull.pull.html_url}#pullrequestreview-5`,
    state: "COMMENTED",
    submitted_at: earlier,
    body: "Review body now",
  };
  readonly reviewComment = {
    ...this.examplePull.comments[0],
    id: 9,
    node_id: "PRRC_nine",
    pull_request_review_id: 5,
    created_at: earlier,
    updated_at: later,
    commit_id: head,
    body: "Review comment now",
  };
  readonly issueComment = {
    id: 7,
    node_id: "IC_seven",
    created_at: earlier,
    updated_at: later,
    body: "Issue comment now",
    user: { login: "example-user" },
    html_url: `${this.examplePull.pull.html_url}#issuecomment-7`,
  };

  constructor(
    dir: string,
    private readonly history: Record<string, Edit[]>
  ) {
    super(dir, [example(12)]);
  }

  override async command(argv: string[]) {
    const read = argv.at(-1)?.replace(`repos/${repository}/`, "");
    if (argv[2] === "graphql") {
      const node = argv.find((arg) => arg.startsWith("id="))?.slice(3);
      if (node)
        return JSON.stringify([
          { data: { node: { userContentEdits: { nodes: this.history[node] ?? [] } } } },
        ]);
      const reviews = [
        { id: "PRR_five", databaseId: 5, lastEditedAt: later },
        { id: "PRR_twelve", databaseId: 12, lastEditedAt: null },
      ];
      return JSON.stringify([
        { data: { repository: { pullRequest: { reviews: { nodes: reviews } } } } },
      ]);
    }
    if (read === "pulls/12/reviews?per_page=100")
      return JSON.stringify([[this.earlierReview, this.examplePull.review]]);
    if (read === "pulls/12/comments?per_page=100")
      return JSON.stringify([[...this.examplePull.comments, this.reviewComment]]);
    if (read === "issues/12/comments?per_page=100") return JSON.stringify([[this.issueComment]]);
    return super.command(argv);
  }
}

test("a comment, review comment or review edited after the cut is served with its body at the cut", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-comments-at-cut."));
  try {
    const sources = new EditedComments(dir, {
      IC_seven: [
        { editedAt: earlier, diff: "Issue comment at the cut" },
        { editedAt: later, diff: "Issue comment now" },
      ],
      PRRC_nine: [
        { editedAt: earlier, diff: "Review comment first" },
        { editedAt: edited, diff: "Review comment at the cut" },
        { editedAt: later, diff: "Review comment now" },
      ],
      PRR_five: [
        { editedAt: earlier, diff: "Review body at the cut" },
        { editedAt: later, diff: "Review body now" },
      ],
    });
    const kase = await reviewerCase(sources);
    const served = (read: string) =>
      kase?.world.github.find(({ match }) => match === restRead(read))?.stdout;
    expect(served("issues/12/comments")).toEqual([
      { ...sources.issueComment, body: "Issue comment at the cut", updated_at: earlier },
    ]);
    expect(served("pulls/12/comments")).toEqual([
      { ...sources.reviewComment, body: "Review comment at the cut", updated_at: edited },
    ]);
    expect(served("pulls/12/reviews")).toEqual([
      { ...sources.earlierReview, body: "Review body at the cut" },
    ]);
    const view = kase?.world.github.find(({ match }) => match === "^gh pr view(?: |$)")?.stdout;
    expect(view).toMatchObject({
      comments: [{ body: "Issue comment at the cut" }],
      reviews: [{ body: "Review body at the cut" }],
    });
    expect(JSON.stringify(kase)).not.toContain(" now");
  } finally {
    await rm(dir, { recursive: true });
  }
});

test("a comment whose edit history gives no body at the cut drops the case", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-comments-at-cut."));
  try {
    const stages: string[] = [];
    const sources = new EditedComments(dir, {
      IC_seven: [
        { editedAt: earlier, diff: null },
        { editedAt: later, diff: "Issue comment now" },
      ],
      PRRC_nine: [{ editedAt: earlier, diff: "Review comment at the cut" }],
      PRR_five: [{ editedAt: earlier, diff: "Review body at the cut" }],
    });
    expect(await reviewerCase(sources, (stage) => stages.push(stage))).toBeUndefined();
    expect(stages).toEqual(["comment-at-cut"]);
  } finally {
    await rm(dir, { recursive: true });
  }
});

/** EditedComments with ten issue comments in place of its one, each edited after the cut. It counts
 * the edit-history reads in flight, each from its call to its answer. Replay asks for the reads of
 * every comment in one pass, before any answer can come back, so the count reaches all that the
 * bound lets through. */
class ManyEditedComments extends EditedComments {
  readonly issueComments = Array.from({ length: 10 }, (_, i) => ({
    ...this.issueComment,
    id: 100 + i,
    node_id: `IC_${i}`,
    body: `Issue comment ${i} now`,
    html_url: `${this.examplePull.pull.html_url}#issuecomment-${100 + i}`,
  }));
  inFlight = 0;
  mostInFlight = 0;

  private async counted<T>(read: () => Promise<T>) {
    this.inFlight++;
    this.mostInFlight = Math.max(this.mostInFlight, this.inFlight);
    try {
      return await read();
    } finally {
      this.inFlight--;
    }
  }

  override commentEdits(node: string) {
    return this.counted(() => super.commentEdits(node));
  }

  override reviewEdits(number: number) {
    return this.counted(() => super.reviewEdits(number));
  }

  override async command(argv: string[]) {
    if (argv.at(-1) === `repos/${repository}/issues/12/comments?per_page=100`)
      return JSON.stringify([this.issueComments]);
    return super.command(argv);
  }
}

test("ten comments edited after the cut are read at most 4 at once and served with their bodies at the cut", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-comments-at-cut."));
  try {
    const history: Record<string, Edit[]> = {
      PRRC_nine: [
        { editedAt: edited, diff: "Review comment at the cut" },
        { editedAt: later, diff: "Review comment now" },
      ],
      PRR_five: [
        { editedAt: earlier, diff: "Review body at the cut" },
        { editedAt: later, diff: "Review body now" },
      ],
    };
    for (let i = 0; i < 10; i++)
      history[`IC_${i}`] = [
        { editedAt: earlier, diff: `Issue comment ${i} at the cut` },
        { editedAt: later, diff: `Issue comment ${i} now` },
      ];
    const sources = new ManyEditedComments(dir, history);
    const kase = await reviewerCase(sources);
    // 13 reads: the reviews' edit times, and the histories of the review, the review comment and
    // the ten issue comments.
    expect(sources.mostInFlight).toBe(4);
    const served = (read: string) =>
      kase?.world.github.find(({ match }) => match === restRead(read))?.stdout;
    expect(served("issues/12/comments")).toEqual(
      sources.issueComments.map((row, i) => ({
        ...row,
        body: `Issue comment ${i} at the cut`,
        updated_at: earlier,
      }))
    );
    expect(served("pulls/12/comments")).toEqual([
      { ...sources.reviewComment, body: "Review comment at the cut", updated_at: edited },
    ]);
    expect(served("pulls/12/reviews")).toEqual([
      { ...sources.earlierReview, body: "Review body at the cut" },
    ]);
    expect(JSON.stringify(kase)).not.toContain(" now");
  } finally {
    await rm(dir, { recursive: true });
  }
});

const repoRef = { id: 100, name: "legion", url: `https://api.github.com/repos/${repository}` };
/** A pull request as GitHub's check runs name it, with the head and base given. */
const runPull = (number: number, headSha: string, baseSha: string) => ({
  base: { ref: "main", repo: repoRef, sha: baseSha },
  head: { ref: `legion/DEMO-${number}`, repo: repoRef, sha: headSha },
  id: 7000 + number,
  number,
  url: `https://api.github.com/repos/${repository}/pulls/${number}`,
});
// Example 12 as each check run of its head names it at the cut. The stage puts the case's head in
// place of `{{HEAD}}`, as in the pull request's own answer.
const ownAtCut = runPull(12, "{{HEAD}}", base);
const laterHead = "c".repeat(40);
const laterBase = "9".repeat(40);

/** A check run of the head, started and completed before the cut, as GitHub answers it. */
function checkRun(id: number, pullRequests: object[], fields: object = {}) {
  return {
    id,
    name: `check ${id}`,
    head_sha: head,
    status: "completed",
    conclusion: "success",
    started_at: earlier,
    completed_at: edited,
    output: {
      annotations_count: 0,
      annotations_url: `https://api.github.com/repos/${repository}/check-runs/${id}/annotations`,
      summary: null,
      text: null,
      title: null,
    },
    pull_requests: pullRequests,
    ...fields,
  };
}

/** Example 12 whose head has check runs, read after the cut. GitHub's answer for the pull request
 * names its repositories, and its issue events give each close and reopen. */
class CheckRuns extends FixtureSources {
  runs: object[] = [];
  events: object[] = [];

  override async command(argv: string[]) {
    const read = argv.at(-1)?.replace(`repos/${repository}/`, "");
    if (read === "pulls/12") {
      const { pull } = example(12);
      const repo = { ...repoRef, full_name: repository };
      return JSON.stringify({
        ...pull,
        id: 7012,
        url: `https://api.github.com/repos/${repository}/pulls/12`,
        head: { ...pull.head, repo },
        base: { ...pull.base, repo },
      });
    }
    if (read === `commits/${head}/check-runs?filter=all&per_page=100`)
      return JSON.stringify([{ total_count: this.runs.length, check_runs: this.runs }]);
    if (read === "issues/12/events?per_page=100") return JSON.stringify([this.events]);
    return super.command(argv);
  }
}

const servedRuns = (kase: Case) =>
  kase.world.github.find(
    ({ match }) => match === restRead(`commits/(?:${head}|{{HEAD}})/check-runs`)
  )?.stdout;

/** The reviewer case of example 12, built from these check runs and issue events. */
async function checkRunCase(runs: object[], events: object[] = []) {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-check-runs."));
  try {
    const sources = new CheckRuns(dir, [example(12)]);
    sources.runs = runs;
    sources.events = events;
    const kase = await reviewerCase(sources);
    if (!kase) throw new Error("Expected a rebuilt case");
    return kase;
  } finally {
    await rm(dir, { recursive: true });
  }
}

test("a check run that names the pull request at a later head and base is served with its head and base at the cut", async () => {
  const run = checkRun(1, [runPull(12, laterHead, laterBase)]);
  expect(servedRuns(await checkRunCase([run]))).toEqual({
    total_count: 1,
    check_runs: [{ ...run, pull_requests: [ownAtCut] }],
  });
});

test("a check run's entry of another pull request is dropped", async () => {
  const run = checkRun(1, [runPull(13, laterHead, laterBase), runPull(12, laterHead, laterBase)]);
  expect(servedRuns(await checkRunCase([run]))).toEqual({
    total_count: 1,
    check_runs: [{ ...run, pull_requests: [ownAtCut] }],
  });
});

test("no check run names a pull request that was closed at the cut, though it was reopened since", async () => {
  const run = checkRun(1, [runPull(12, laterHead, laterBase)]);
  const events = [
    { event: "closed", created_at: earlier },
    { event: "reopened", created_at: later },
  ];
  expect(servedRuns(await checkRunCase([run], events))).toEqual({
    total_count: 1,
    check_runs: [{ ...run, pull_requests: [] }],
  });
});

test("check runs read while runs wait or go on and the pull request is open, and read again once all are done and the App's settings changed, give equal bytes", async () => {
  const identity = {
    id: 1,
    slug: "example-ci",
    node_id: "A_example",
    owner: { login: "example" },
    name: "Example CI",
    html_url: "https://github.com/apps/example-ci",
    created_at: "2025-01-01T00:00:00Z",
  };
  // The App as GitHub answers it at the time of the read, with its settings then.
  const app = (updated_at: string, permissions: Record<string, string>) => ({
    ...identity,
    description: `Runs the checks, as of ${updated_at}`,
    external_url: "https://ci.example.invalid",
    updated_at,
    permissions,
    events: Object.keys(permissions),
  });
  const settingsBefore = app("2025-06-01T00:00:00Z", { checks: "write" });
  const settingsAfter = app(later, { checks: "write", statuses: "write" });
  const open = [runPull(12, head, base)];
  const running = { status: "in_progress", conclusion: null, completed_at: null };
  // The run that was going on at the cut completed after it, with a failure and its output.
  const failed = {
    conclusion: "failure",
    completed_at: later,
    output: {
      annotations_count: 2,
      annotations_url: `https://api.github.com/repos/${repository}/check-runs/2/annotations`,
      summary: "2 tests failed",
      text: null,
      title: "Unit tests",
    },
  };
  // A run queued before the cut and still queued at the first read: GitHub gives its time in the
  // queue as its start time, then the time it started once it does, after the cut.
  const queued = { status: "queued", conclusion: null, completed_at: null };
  const first = await checkRunCase([
    checkRun(1, open, { app: settingsBefore }),
    checkRun(2, open, { app: settingsBefore, ...running }),
    checkRun(3, open, { app: settingsBefore, ...queued }),
  ]);
  const second = await checkRunCase(
    [
      checkRun(1, [], { app: settingsAfter }),
      checkRun(2, [], { app: settingsAfter, ...failed }),
      checkRun(3, [], { app: settingsAfter, started_at: later, completed_at: later }),
    ],
    [{ event: "closed", created_at: later }]
  );
  expect(encodeCase(second).bytes).toBe(encodeCase(first).bytes);
  expect(servedRuns(second)).toEqual({
    total_count: 2,
    check_runs: [
      checkRun(1, [ownAtCut], { app: identity }),
      checkRun(2, [ownAtCut], { app: identity, ...running }),
    ],
  });
});

test("a review comment whose commit or line moved or went null after the cut is served with its original placement, and two builds give equal bytes", async () => {
  const dirs = await Promise.all(
    ["first", "second"].map((name) =>
      mkdtemp(path.join(tmpdir(), `own-work-comment-place-${name}.`))
    )
  );
  const examplePull = example(12);
  const multi = {
    ...examplePull.comments[0],
    id: 21,
    node_id: "PRRC_multi",
    pull_request_review_id: 5,
    created_at: earlier,
    updated_at: earlier,
    commit_id: head,
    original_commit_id: head,
    position: 14,
    original_position: 14,
    line: 20,
    original_line: 20,
    start_line: 18,
    original_start_line: 18,
    side: "RIGHT",
    start_side: "RIGHT",
    body: "Multi-line comment",
  };
  const single = {
    ...examplePull.comments[1],
    id: 22,
    node_id: "PRRC_single",
    pull_request_review_id: 5,
    created_at: earlier,
    updated_at: earlier,
    commit_id: head,
    original_commit_id: head,
    position: 8,
    original_position: 8,
    line: 9,
    original_line: 9,
    start_line: null,
    original_start_line: null,
    side: "RIGHT",
    start_side: null,
    body: "Single-line comment",
  };
  class MovedComments extends FixtureSources {
    constructor(
      dir: string,
      private readonly reviewComments: object[]
    ) {
      super(dir, [example(12)]);
    }

    override async command(argv: string[]) {
      if (argv.at(-1) === `repos/${repository}/pulls/12/comments?per_page=100`)
        return JSON.stringify([[...examplePull.comments, ...this.reviewComments]]);
      return super.command(argv);
    }
  }
  try {
    const first = await reviewerCase(new MovedComments(dirs[0] ?? "", [multi, single]));
    // After a later push, the first comment moved down and the second became outdated.
    const second = await reviewerCase(
      new MovedComments(dirs[1] ?? "", [
        { ...multi, commit_id: laterHead, position: 21, line: 27, start_line: 25 },
        { ...single, commit_id: laterHead, position: null, line: null, start_line: null },
      ])
    );
    if (!first || !second) throw new Error("Expected rebuilt cases");
    expect(encodeCase(second).bytes).toBe(encodeCase(first).bytes);
    expect(
      second.world.github.find(({ match }) => match === restRead("pulls/12/comments"))?.stdout
    ).toEqual([multi, single]);
  } finally {
    await Promise.all(dirs.map((dir) => rm(dir, { recursive: true })));
  }
});

/** Example 12 with prior reviews and a pull-request timeline that can carry dismissals or fail. */
class DismissedReviews extends FixtureSources {
  readonly examplePull = example(12);
  timeline: object[] = [];
  timelineFailure?: string;

  constructor(
    dir: string,
    private readonly priorReviews: Array<Example["review"]>
  ) {
    super(dir, [example(12)]);
  }

  override async command(argv: string[]) {
    const read = argv.at(-1)?.replace(`repos/${repository}/`, "");
    if (argv[2] === "graphql") {
      const nodes = [...this.priorReviews, this.examplePull.review].map((item) => ({
        id: `PRR_${item.id}`,
        databaseId: item.id,
        lastEditedAt: null,
      }));
      return JSON.stringify([{ data: { repository: { pullRequest: { reviews: { nodes } } } } }]);
    }
    if (read === "pulls/12/reviews?per_page=100")
      return JSON.stringify([[...this.priorReviews, this.examplePull.review]]);
    if (read === "issues/12/timeline?per_page=100") {
      if (this.timelineFailure) throw new ReadFailure(argv, 1, this.timelineFailure);
      return JSON.stringify([this.timeline]);
    }
    return super.command(argv);
  }
}

test("a review dismissed after the cut keeps its prior state, one dismissed before the cut stays DISMISSED, and two builds give equal bytes", async () => {
  const dirs = await Promise.all(
    ["first", "second"].map((name) => mkdtemp(path.join(tmpdir(), `own-work-dismissed-${name}.`)))
  );
  const examplePull = example(12);
  const dismissedAfter = {
    ...examplePull.review,
    id: 5,
    html_url: `${examplePull.pull.html_url}#pullrequestreview-5`,
    state: "CHANGES_REQUESTED",
    submitted_at: earlier,
    body: "Dismissed after cut",
  };
  const dismissedBefore = {
    ...examplePull.review,
    id: 6,
    html_url: `${examplePull.pull.html_url}#pullrequestreview-6`,
    state: "DISMISSED",
    submitted_at: earlier,
    body: "Dismissed before cut",
  };
  const beforeEvent = {
    event: "review_dismissed",
    created_at: edited,
    dismissed_review: { review_id: 6, state: "approved" },
  };
  const afterEvent = {
    event: "review_dismissed",
    created_at: later,
    dismissed_review: { review_id: 5, state: "changes_requested" },
  };
  try {
    const firstSources = new DismissedReviews(dirs[0] ?? "", [dismissedAfter, dismissedBefore]);
    firstSources.timeline = [beforeEvent];
    const first = await reviewerCase(firstSources);
    const secondSources = new DismissedReviews(dirs[1] ?? "", [
      { ...dismissedAfter, state: "DISMISSED" },
      dismissedBefore,
    ]);
    secondSources.timeline = [beforeEvent, afterEvent];
    const second = await reviewerCase(secondSources);
    if (!first || !second) throw new Error("Expected rebuilt cases");
    expect(encodeCase(second).bytes).toBe(encodeCase(first).bytes);
    expect(
      second.world.github.find(({ match }) => match === restRead("pulls/12/reviews"))?.stdout
    ).toEqual([dismissedAfter, dismissedBefore]);
    expect(
      second.world.github.find(({ match }) => match === "^gh pr view(?: |$)")?.stdout
    ).toMatchObject({
      reviews: [
        { body: "Dismissed after cut", state: "CHANGES_REQUESTED" },
        { body: "Dismissed before cut", state: "DISMISSED" },
      ],
    });
  } finally {
    await Promise.all(dirs.map((dir) => rm(dir, { recursive: true })));
  }
});

test.each([
  ["the timeline cannot be read", "gh: Forbidden (HTTP 403)\n", []],
  ["the timeline omits the dismissal", undefined, []],
])(
  "a dismissed review where %s drops the case as review-timeline-at-cut",
  async (_, failure, timeline) => {
    const dir = await mkdtemp(path.join(tmpdir(), "own-work-dismissed-drop."));
    const examplePull = example(12);
    const dismissed = {
      ...examplePull.review,
      id: 5,
      html_url: `${examplePull.pull.html_url}#pullrequestreview-5`,
      state: "DISMISSED",
      submitted_at: earlier,
      body: "Dismissed review",
    };
    try {
      const sources = new DismissedReviews(dir, [dismissed]);
      sources.timelineFailure = failure;
      sources.timeline = timeline;
      const stages: string[] = [];
      expect(await reviewerCase(sources, (stage) => stages.push(stage))).toBeUndefined();
      expect(stages).toEqual(["review-timeline-at-cut"]);
    } finally {
      await rm(dir, { recursive: true });
    }
  }
);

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
    await expect(index.githubMedia(range, patch)).resolves.toEqual({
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
    // `--name-only` lists the files of the diff gh reads, so it fails as the diff does.
    for (const [flags, stderr] of [
      [["--patch"], timeout],
      [[], reset],
      [["--name-only"], reset],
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
    await expect(index.githubObjectPages(paged)).rejects.toThrow("(HTTP 504)");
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
  // gh v2.98.0's stderr where GitHub refuses a diff of more than 300 files, else of more than
  // 20,000 lines, with this case's pull request in the URL.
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
