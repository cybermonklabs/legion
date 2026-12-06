// What the own-work search's test files share: the sessions, times, commits and issue of one
// example; a testing step and a pass; a reviewer's review with one finding, as a search candidate,
// and a judge's verdict of it; session stores that no test reads; and numbered reviewer examples
// with the GitHub and Dispatch reads that give them, and the reviewer act of one built at its cut.

import type { CaptureWindow, WriteDiscovery } from "./own-work-search-discovery";
import { type BranchCommit, SearchIndex } from "./own-work-search-index";
import { applyVerdict, type Judgment } from "./own-work-search-judge";
import { type Check, type Result, repository, type Step } from "./own-work-search-model";
import { type Candidate, caseFor, Replay } from "./own-work-search-replay";
import {
  type Comment,
  type Pull,
  type Review,
  Sources,
  type StepTask,
  type Transcript,
} from "./own-work-search-sources";
import type { CaseScanDependencies } from "./rebuild";

export const author = "00000000-0000-4000-8000-000000000001";
export const reader = "00000000-0000-4000-8000-000000000002";
export const at = "2026-01-01T12:00:00.000Z";
export const head = "a".repeat(40);
export const base = "b".repeat(40);
export const issue = "EXAMPLE-1";
export const step: Step = {
  id: "test-step",
  issue,
  step: 3,
  role: "tester",
  type: "testing",
  session: reader,
  started_at: at,
  ended_at: "2026-01-01T14:00:00Z",
};
export const pass: Result = {
  id: "one-pass",
  commit_sha: head,
  session: author,
  verdict: "pass",
  created_at: at,
};
export const check: Check = { block_id: "unit", when: "before_merge", results: [pass] };

/** A `Sources` argument for a test that reads no transcript: it names no store. */
export const noStores = {
  services: [],
  env: { PGSERVICEFILE: "/example/service", PGPASSFILE: "/example/passfile" },
};

/** The stage's capture boundary without a network or session store, with `task` as the
 * transcript's task. Tests can inspect the full staged bundle by replacing `scan`, including reads
 * absent from the case JSON. */
export function fixtureCapture(
  scan: CaseScanDependencies["scan"] = async () => "clean",
  task = "Review the pull request"
): CaseScanDependencies {
  return {
    dispatch: async (_env, paths) =>
      paths.map((path) => ({
        path,
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ resolved_repo: "cybermonklabs/legion" }),
      })),
    transcript: async () =>
      JSON.stringify({
        type: "message",
        id: "task",
        timestamp: at,
        message: { role: "user", content: task },
      }),
    scan,
  };
}

export const findingText = "quotable evidence: the new check rejects a valid input";
export const repo = "cybermonklabs/legion";
const url = `https://github.com/${repo}/pull/12`;
export const review: Review = {
  id: 31,
  html_url: `${url}#pullrequestreview-31`,
  body: "proof quote goes in private facts",
  state: "CHANGES_REQUESTED",
  commit_id: head,
  submitted_at: at,
  user: { login: "example-reviewer" },
};

export function exampleCandidate(): Candidate {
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

export const approved = {
  review: "behavior",
  ownPass: "unknown",
  behaviorFindings: [1],
  reviewEvidence: findingText,
  ownPassEvidence: "The transcript does not show whether it was the same session.",
} satisfies Judgment["verdict"];

// Times before the cut, between them, and after the cut; and a head the pull request moved to
// after the cut.
export const earlier = "2026-01-01T11:00:00Z";
export const edited = "2026-01-01T11:30:00Z";
export const later = "2026-01-02T08:00:00Z";
export const laterHead = "c".repeat(40);

const submitted = "2026-01-01T12:00:10.000Z";
const implementer = "00000000-0000-4000-8000-000000000111";
export const branchCommit = (sha: string, date: string) => ({
  sha,
  commit: { committer: { date } },
});
// The base branch's tip at the cut: the commit that its last push before the cut left it at.
export const baseAtCut = branchCommit(base, "2026-01-01T11:00:00Z");
/** A change to a branch as GitHub's repository activity lists it, with the commit it left. */
export const change = (after: string, timestamp: string, activity_type = "push") => ({
  activity_type,
  after,
  timestamp,
});

/** A numbered reviewer example: its issue and pull request, the reviewer's session, review, two
 * findings, steps and transcript, and whether Dispatch records an implementer's pass at its head. */
export type Example = {
  issue: string;
  session: string;
  pull: Pull & { body: string; head: Pull["head"] & { repo: { full_name: string } } };
  review: Review;
  comments: Comment[];
  task: StepTask;
  transcript: Transcript;
  ownPass: boolean;
};

export function example(
  number: number,
  body = "Synthetic pull request body",
  ownPass = false
): Example {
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
  } satisfies Example["pull"];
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
    node_id: `PRRC_${number}_${i + 1}`,
    pull_request_review_id: review.id,
    created_at: submitted,
    updated_at: submitted,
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

export class FixtureSources extends Sources {
  readonly commands: string[][] = [];
  /** The configured stores' recorded writes, as one synthetic store read at a fixed time. */
  writeDiscovery: WriteDiscovery = {
    source: "synthetic-corpus",
    covered: true,
    reads: [],
    candidates: [],
  };
  override async recordedWrites(window: CaptureWindow): Promise<WriteDiscovery> {
    const { covered, reads } = this.writeDiscovery;
    return {
      ...this.writeDiscovery,
      reads: reads.length
        ? reads
        : [
            {
              store: "fixture",
              window,
              readAt: "2026-01-02T12:00:00.000Z",
              retentionDays: 14,
              complete: covered,
              covered,
            },
          ],
    };
  }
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
    const transcript = this.examples.find(({ session }) => session === id)?.transcript;
    if (!transcript) return undefined;
    // Handwritten fixture outputs are synchronous unless a test supplies a distinct result
    // time. Production capture always keeps the actual tool-result entry's timestamp.
    return {
      ...transcript,
      turns: transcript.turns.map((turn) => ({
        ...turn,
        commands: turn.commands.map((call) => ({
          ...call,
          ...(call.output !== undefined && call.outputAt === undefined && { outputAt: call.at }),
        })),
      })),
    };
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
    if (argv[2] === "graphql") {
      // When each review was last edited, which GitHub's REST reviews omit: no example's was.
      const number = Number(argv.find((arg) => arg.startsWith("number="))?.slice(7));
      const target = this.examples.find(({ pull }) => pull.number === number);
      if (!target) throw new Error(`unexpected fixture GraphQL read: ${value}`);
      const { id } = target.review;
      const nodes = [{ id: `PRR_${id}`, databaseId: id, lastEditedAt: null }];
      return JSON.stringify([{ data: { repository: { pullRequest: { reviews: { nodes } } } } }]);
    }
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
    if (route === `actions/runs?head_sha=${head}&per_page=100`) return '[{"workflow_runs":[]}]';
    if (route === `contents/AGENTS.md?ref=${base}`)
      return JSON.stringify({
        type: "file",
        path: "AGENTS.md",
        encoding: "base64",
        content: Buffer.from("Synthetic base guidance\n").toString("base64"),
      });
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

/** The reviewer act of example 12 built at its cut: its candidate, and its case, whose evidence
 * applies a verdict that every finding changes behavior. Undefined where replay drops it. */
export async function reviewerAct(
  sources: FixtureSources,
  note: (stage: string) => void = () => {},
  historicalReads = false
) {
  const examplePull = example(12);
  const replay = new Replay(new SearchIndex(sources), note, historicalReads);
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
  applyVerdict(
    candidate,
    {
      id: `Review${examplePull.review.id}`,
      review: "behavior",
      ownPass: "no",
      behaviorFindings: (candidate.findings ?? []).map((_, i) => i + 1),
    },
    note
  );
  const evidence = candidate.evidence.find(({ kind }) => kind === "own-work-2");
  if (!evidence) throw new Error("Expected own-work-2 evidence");
  return { candidate, kase: caseFor(candidate, evidence) };
}

/** The reviewer case of example 12, built at its cut; undefined where replay drops it. */
export async function reviewerCase(
  sources: FixtureSources,
  note: (stage: string) => void = () => {},
  historicalReads = false
) {
  return (await reviewerAct(sources, note, historicalReads))?.kase;
}

/** Require the synthetic value that the test's remaining assertions exercise. */
export function requiredFixture<T>(value: T | undefined): T {
  if (value === undefined) throw new Error("Synthetic fixture was not produced");
  return value;
}
