import { expect, it } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  type Example,
  earlier,
  edited,
  example,
  FixtureSources,
  head,
  later,
  laterHead,
  reviewerAct,
  reviewerCase,
} from "./own-work-search-fixtures";
import { restRead } from "./own-work-search-github";
import { repository } from "./own-work-search-model";
import { encodeCase } from "./own-work-search-record";
import type { Candidate } from "./own-work-search-replay";
import { ReadFailure } from "./own-work-search-sources";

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

it("a comment, review comment or review edited after the cut is served with its body at the cut", async () => {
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

it("a comment whose edit history gives no body at the cut drops the case", async () => {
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

it("ten comments edited after the cut are read at most 4 at once and served with their bodies at the cut", async () => {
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

/** What GitHub gives at one read as it is at the time of that read. */
type AtRead = {
  // The repository's name, which every URL of a comment or review holds.
  name: string;
  association: string;
  reactions: number;
  profile: { type: string; site_admin: boolean };
  minimized: { reason: string } | null;
  app: { permissions: Record<string, string>; updated_at: string };
  // Whether the case's own review was dismissed, and its body and findings rewritten, after it
  // was submitted.
  rewritten: boolean;
};

/** The edit history of example 12's review and of its findings: each as submitted, then rewritten
 * after the cut. */
function rewrites(): Record<string, Edit[]> {
  const { review, comments } = example(12);
  const submitted = review.submitted_at ?? "";
  const history = (body: string) => [
    { editedAt: submitted, diff: body },
    { editedAt: later, diff: `${body} (rewritten)` },
  ];
  return Object.fromEntries([
    ["PRR_twelve", history(review.body ?? "")],
    ...comments.map((comment) => [comment.node_id, history(comment.body)]),
  ]);
}

type Posted = {
  id: number;
  user: { login: string };
  body?: string | null;
  pull_request_review_id?: number;
};

/** EditedComments as GitHub answers it at one read: each review, review comment and issue comment
 * with its URLs, its author's profile and relation to the repository, and its reactions as they
 * are at that read; each issue comment and check run made through an App, with the App's settings
 * and owner's profile then; and, where `rewritten`, the case's own review dismissed and it and its
 * findings rewritten. */
class ReadAt extends EditedComments {
  constructor(
    dir: string,
    private readonly read: AtRead
  ) {
    super(dir, {
      IC_seven: [
        { editedAt: earlier, diff: "Issue comment at the cut" },
        { editedAt: later, diff: "Issue comment now" },
      ],
      PRRC_nine: [
        { editedAt: earlier, diff: "Review comment at the cut" },
        { editedAt: later, diff: "Review comment now" },
      ],
      PRR_five: [
        { editedAt: earlier, diff: "Review body at the cut" },
        { editedAt: later, diff: "Review body now" },
      ],
      ...rewrites(),
    });
  }

  override async command(argv: string[]) {
    const { name, association, reactions, profile, minimized, app, rewritten } = this.read;
    const read = argv.at(-1)?.replace(`repos/${repository}/`, "").replace("?per_page=100", "");
    const account = (login: string) => ({
      login,
      id: 41,
      node_id: "U_41",
      avatar_url: "https://avatars.githubusercontent.com/u/41?v=4",
      url: `https://api.github.com/users/${login}`,
      html_url: `https://github.com/${login}`,
      ...profile,
    });
    // The App as GitHub answers it at this read, with its owner's profile and settings then.
    const madeBy = {
      id: 9,
      slug: "example-app",
      node_id: "A_nine",
      owner: account("example-org"),
      name: "Example App",
      description: `Posts comments and checks, as of ${app.updated_at}`,
      external_url: "https://app.example.invalid",
      html_url: "https://github.com/apps/example-app",
      created_at: "2025-01-01T00:00:00Z",
      ...app,
      events: Object.keys(app.permissions),
    };
    if (argv[2] === "graphql" && !argv.some((arg) => arg.startsWith("id="))) {
      const reviews = [
        { id: "PRR_five", databaseId: 5, lastEditedAt: later },
        { id: "PRR_twelve", databaseId: 12, lastEditedAt: rewritten ? later : null },
      ];
      return JSON.stringify([
        { data: { repository: { pullRequest: { reviews: { nodes: reviews } } } } },
      ]);
    }
    if (read === "issues/12/timeline") {
      const dismissed = { review_id: 12, state: "changes_requested" };
      const events = [
        { event: "review_dismissed", created_at: later, dismissed_review: dismissed },
      ];
      return JSON.stringify([rewritten ? events : []]);
    }
    if (read === `commits/${head}/check-runs?filter=all&per_page=100`) {
      const run = {
        id: 1,
        name: "unit",
        head_sha: head,
        status: "completed",
        conclusion: "success",
        started_at: earlier,
        completed_at: edited,
        app: madeBy,
        pull_requests: [],
      };
      return JSON.stringify([{ total_count: 1, check_runs: [run] }]);
    }
    const answer = await super.command(argv);
    if (
      read !== "pulls/12/reviews" &&
      read !== "pulls/12/comments" &&
      read !== "issues/12/comments"
    )
      return answer;
    const web = `https://github.com/${name}/pull/12`;
    const pull = `https://api.github.com/repos/${name}/pulls/12`;
    const atRead = (row: Posted) => {
      const posted = { ...row, user: account(row.user.login), author_association: association };
      const counts = { total_count: reactions, "+1": reactions, heart: 0 };
      if (read === "pulls/12/reviews") {
        const html = `${web}#pullrequestreview-${row.id}`;
        const links = { html: { href: html }, pull_request: { href: pull } };
        const own = rewritten && row.id === 12;
        return {
          ...posted,
          ...(own && { state: "DISMISSED", body: `${row.body} (rewritten)` }),
          html_url: html,
          pull_request_url: pull,
          _links: links,
        };
      }
      if (read === "pulls/12/comments") {
        const url = `https://api.github.com/repos/${name}/pulls/comments/${row.id}`;
        const html = `${web}#discussion_r${row.id}`;
        const links = { self: { href: url }, html: { href: html }, pull_request: { href: pull } };
        const own = rewritten && row.pull_request_review_id === 12;
        return {
          ...posted,
          ...(own && { body: `${row.body} (rewritten)`, updated_at: later }),
          url,
          html_url: html,
          pull_request_url: pull,
          _links: links,
          reactions: counts,
        };
      }
      return {
        ...posted,
        url: `https://api.github.com/repos/${name}/issues/comments/${row.id}`,
        html_url: `${web}#issuecomment-${row.id}`,
        issue_url: `https://api.github.com/repos/${name}/issues/12`,
        reactions: counts,
        minimized,
        performed_via_github_app: madeBy,
      };
    };
    const pages = JSON.parse(answer) as Posted[][];
    return JSON.stringify(pages.map((page) => page.map(atRead)));
  }
}

it("two builds of one case, the second read after a new reaction, an App's changed permission and owner's profile, a changed author association and profile, a hidden comment, a renamed repository, and the case's review dismissed and it and its findings rewritten, give equal bytes, evidence and judge input", async () => {
  const dirs = await Promise.all(
    ["first", "second"].map((name) => mkdtemp(path.join(tmpdir(), `own-work-read-now-${name}.`)))
  );
  try {
    const first = await reviewerAct(
      new ReadAt(dirs[0] ?? "", {
        name: repository,
        association: "CONTRIBUTOR",
        reactions: 0,
        profile: { type: "User", site_admin: false },
        minimized: null,
        app: { permissions: { issues: "write" }, updated_at: "2025-06-01T00:00:00Z" },
        rewritten: false,
      })
    );
    const sources = new ReadAt(dirs[1] ?? "", {
      name: "example-owner/renamed",
      association: "MEMBER",
      reactions: 1,
      profile: { type: "Organization", site_admin: true },
      minimized: { reason: "outdated" },
      app: { permissions: { issues: "write", checks: "write" }, updated_at: later },
      rewritten: true,
    });
    const second = await reviewerAct(sources);
    if (!first || !second) throw new Error("Expected rebuilt cases");
    expect(encodeCase(second.kase).bytes).toBe(encodeCase(first.kase).bytes);
    // The review and findings the judge reads, and the record keeps beside the case.
    const judged = ({ candidate }: { candidate: Candidate }) =>
      JSON.stringify([candidate.review, candidate.findings]);
    expect(judged(second)).toBe(judged(first));
    const served = (read: string) =>
      second.kase.world.github.find(({ match }) => match === restRead(read))?.stdout;
    const account = (login: string) => ({ login, id: 41, node_id: "U_41" });
    const web = `https://github.com/${repository}/pull/12`;
    const api = `https://api.github.com/repos/${repository}`;
    const app = {
      id: 9,
      slug: "example-app",
      node_id: "A_nine",
      owner: account("example-org"),
      name: "Example App",
      html_url: "https://github.com/apps/example-app",
      created_at: "2025-01-01T00:00:00Z",
    };
    expect(served("issues/12/comments")).toEqual([
      {
        ...sources.issueComment,
        body: "Issue comment at the cut",
        updated_at: earlier,
        user: account("example-user"),
        url: `${api}/issues/comments/7`,
        html_url: `${web}#issuecomment-7`,
        issue_url: `${api}/issues/12`,
        performed_via_github_app: app,
      },
    ]);
    const reviewer = account("legion-reviewer[bot]");
    expect(served("pulls/12/comments")).toEqual([
      {
        ...sources.reviewComment,
        body: "Review comment at the cut",
        updated_at: earlier,
        user: reviewer,
        url: `${api}/pulls/comments/9`,
        html_url: `${web}#discussion_r9`,
        pull_request_url: `${api}/pulls/12`,
        _links: {
          self: { href: `${api}/pulls/comments/9` },
          html: { href: `${web}#discussion_r9` },
          pull_request: { href: `${api}/pulls/12` },
        },
      },
    ]);
    const reviewLinks = (id: number) => ({
      user: reviewer,
      html_url: `${web}#pullrequestreview-${id}`,
      pull_request_url: `${api}/pulls/12`,
      _links: {
        html: { href: `${web}#pullrequestreview-${id}` },
        pull_request: { href: `${api}/pulls/12` },
      },
    });
    expect(served("pulls/12/reviews")).toEqual([
      { ...sources.earlierReview, body: "Review body at the cut", ...reviewLinks(5) },
    ]);
    const view = second.kase.world.github.find(
      ({ match }) => match === "^gh pr view(?: |$)"
    )?.stdout;
    expect(view).toMatchObject({ comments: [{ url: `${web}#issuecomment-7` }] });
    const runs = served(`commits/(?:${head}|{{HEAD}})/check-runs`) as { check_runs: object[] };
    expect(runs.check_runs.map((run) => "app" in run && run.app)).toEqual([app]);
    // The case's own review as submitted: its state before the dismissal, its body and findings
    // before they were rewritten.
    expect(second.candidate.review).toEqual({
      ...sources.examplePull.review,
      commit_id: head,
      ...reviewLinks(12),
    });
    expect(second.kase.world.evidence.ownWork).toEqual({
      kind: "own-work-2",
      head,
      review: `${web}#pullrequestreview-12`,
      findings: sources.examplePull.comments.map(({ path, body }) => ({
        path,
        line: 2,
        text: body,
        behavior: true,
      })),
    });
    expect(`${JSON.stringify(second.kase)}${judged(second)}`).not.toMatch(
      /author_association|reactions|minimized|site_admin|permissions|renamed|rewritten|DISMISSED/
    );
  } finally {
    await Promise.all(dirs.map((dir) => rm(dir, { recursive: true })));
  }
});

it("a review comment whose commit or line moved or went null after the cut is served with its original placement, and two builds give equal bytes", async () => {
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

it("a review dismissed after the cut keeps its prior state, one dismissed before the cut stays DISMISSED, and two builds give equal bytes", async () => {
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

it.each([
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
