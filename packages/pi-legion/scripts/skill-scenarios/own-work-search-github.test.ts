import { expect, it } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  at,
  base,
  baseAtCut,
  branchCommit,
  change,
  earlier,
  edited,
  example,
  FixtureSources,
  head,
  later,
  laterHead,
  reviewerCase,
} from "./own-work-search-fixtures";
import { restRead } from "./own-work-search-github";
import { SearchIndex } from "./own-work-search-index";
import { type Case, repository } from "./own-work-search-model";
import { encodeCase } from "./own-work-search-record";
import { caseFor, Replay } from "./own-work-search-replay";
import { ReadFailure } from "./own-work-search-sources";
import { rowLimit, SCRIPT_RUN } from "./test-limit";

it("a base branch read after the cut is served with the branch's commit at the cut", async () => {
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

it("the base branch's tip at the cut is the commit its last push left, not a commit that a later merge brought in dated before the cut", async () => {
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

it.each([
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

it("two builds of one case, with the base branch's tip moved between them, give equal bytes", async () => {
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

it("a check run that names the pull request at a later head and base is served with its head and base at the cut", async () => {
  const run = checkRun(1, [runPull(12, laterHead, laterBase)]);
  expect(servedRuns(await checkRunCase([run]))).toEqual({
    total_count: 1,
    check_runs: [{ ...run, pull_requests: [ownAtCut] }],
  });
});

it("a check run's entry of another pull request is dropped", async () => {
  const run = checkRun(1, [runPull(13, laterHead, laterBase), runPull(12, laterHead, laterBase)]);
  expect(servedRuns(await checkRunCase([run]))).toEqual({
    total_count: 1,
    check_runs: [{ ...run, pull_requests: [ownAtCut] }],
  });
});

it("no check run names a pull request that was closed at the cut, though it was reopened since", async () => {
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

it("check runs read while runs wait or go on and the pull request is open, and read again once all are done and the App's settings changed, give equal bytes", async () => {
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

it(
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

it(
  "a compare diff over 300 files or 20,000 lines replays gh's refusal for gh pr diff, --patch and --name-only, and reads no patch",
  replayRefusedDiffs,
  rowLimit(SCRIPT_RUN)
);
