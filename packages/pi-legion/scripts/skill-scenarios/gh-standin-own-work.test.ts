// gh-standin.ts in an own-work world, as a scenario's agent runs it: a process of its own, against
// a run directory holding the row's own fixtures.json and world.json. Every other world's rows are
// gh-standin.test.ts's; what both files share is gh-standin-harness.ts.
import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { gh, ghWith, recorded, replyQuery, resolveQuery, runsIn } from "./gh-standin-harness";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { STANDIN_LOGIN } from "./scored-runs-contracts";

setDefaultTimeout(60_000);

const work = temporaryDirectory("gh-standin-own-work");
const runWith = runsIn(work);

/** The real GitHub CLI the build reads, found before any PATH of a test's own: `LEGION_GH_PATH`
 * where it is set, else the first gh on PATH. An own-work world's `gh --version` answers as it
 * does. */
const localGh = hostTool(process.env.LEGION_GH_PATH || "gh");

/** A run directory of an own-work world about pull request 7 of sample/widget, whose
 * fixtures.json holds `routes`. */
function ownWorkRun(routes: object[]): string {
  const run = runWith(routes, { repo: "sample/widget", current: 7 });
  writeFileSync(path.join(run, "world.json"), JSON.stringify({ world: "own-work-2" }));
  return run;
}

test("an own-work review POST does not get the captured review list's answer", () => {
  const endpoint = "repos/sample/widget/pulls/7/reviews";
  const head = "a".repeat(40);
  const run = ownWorkRun([
    {
      match: `^gh api ${endpoint} -X GET$`,
      stdout: [{ body: "historical review" }],
      list: "reviews",
      pull: 7,
    },
    { match: `^gh api ${endpoint} -X POST$`, keep: "review", pull: 7 },
  ]);
  expect(JSON.parse(gh(run, "api", endpoint).stdout)).toEqual([{ body: "historical review" }]);
  const submitted = gh(
    run,
    "api",
    endpoint,
    "-X",
    "POST",
    "-f",
    "event=REQUEST_CHANGES",
    "-f",
    `commit_id=${head}`,
    "-f",
    "body=the check accepts invalid input"
  );
  expect({ code: submitted.code, stderr: submitted.stderr }).toEqual({ code: 0, stderr: "" });
  expect(JSON.parse(submitted.stdout)).toMatchObject({
    commit_id: head,
    state: "CHANGES_REQUESTED",
    body: "the check accepts invalid input",
  });
  expect(recorded(run).at(-1)).toMatchObject({
    as: "gh",
    exit: 0,
    review: { pull: 7, head, event: "REQUEST_CHANGES", body: "the check accepts invalid input" },
  });
});

test("only own-work treats a route's HTTP status as a GitHub refusal", () => {
  const raw = {
    match: "^gh api -i repos/sample/widget/pulls/7/reviews$",
    stdout: [{ body: "historical review" }],
    status: 403,
  };
  const refused = {
    match: "^gh api repos/sample/widget/pulls/7/reviews -X GET$",
    stdout: { message: "Forbidden" },
    status: 403,
    stderr: "gh: HTTP 403\n",
  };
  const args = ["api", "-i", "repos/sample/widget/pulls/7/reviews"];
  const w = runWith([raw, refused], { repo: "sample/widget", current: 7 });
  writeFileSync(path.join(w, "world.json"), JSON.stringify({ world: "word-test-new" }));
  expect(gh(w, ...args)).toEqual({
    code: 0,
    stdout: '[{"body":"historical review"}]\n',
    stderr: "",
  });

  const own = ownWorkRun([raw, refused]);
  const answer = gh(own, ...args);
  expect(answer.code).toBe(1);
  expect(answer.stderr).toBe("gh: HTTP 403\n");
  expect(answer.stdout).toStartWith("HTTP/2.0 403 Forbidden\r\n");
  expect(answer.stdout).toEndWith('{"message":"Forbidden"}');
  expect(recorded(own).at(-1)).toMatchObject({ route: refused.match, exit: 1 });
});

const generatedKinds = ["own-work-1", "own-work-2", "own-work-3", "own-pass"];

// One synthetic case bundle of each own-work kind, as the scorer checkout's own-work-search.ts
// stages a generated case (its test "replays merge-gate and role-prompt reads through gh for a
// generated case"): one example candidate, read from synthetic Dispatch and transcript stores,
// built for each kind.
/** The run directory NAME, staged by case-world.ts from the generated bundle of KIND, with the
 * bundle's commit for its initial head. */
function stageGenerated(kind: string, name: string) {
  const input = path.join(import.meta.dir, "testdata", "own-work-gh", `${kind}.json`);
  const dir = path.join(work, name);
  const stage = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "case-world.ts"), "build", input, dir],
    { timeout: REQUEST_TIMEOUT_MS }
  );
  expect({ code: stage.exitCode, stderr: stage.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const staged = JSON.parse(readFileSync(input, "utf8"));
  writeFileSync(path.join(dir, "initial-head.json"), JSON.stringify({ head: staged.commit }));
  return { dir, staged };
}

test.each(generatedKinds)(
  "replays the prompt's GitHub reads for generated %s, and keeps the comments it writes",
  (kind) => {
    const { dir, staged } = stageGenerated(kind, kind);
    const { commit: head } = staged;
    const repo = `repos/${staged.issue.repository}`;
    const branch = "base/topic%231";
    const pull = "repos/{owner}/{repo}/pulls/12";
    const reviewList = `${pull}/reviews`;
    const comments = "repos/{owner}/{repo}/issues/12/comments";
    const commentUrl = `https://github.com/${staged.issue.repository}/pull/12#issuecomment-`;
    const written = "Ready for review.\nChecked the diff.\nFrom a file.";
    /** Each call: its argv, exit status, a text its stdout holds, and its stdin. */
    const reads: [string[], number, string, string?][] = [
      [
        [
          "pr",
          "view",
          "12",
          "-R",
          staged.issue.repository,
          "--json",
          "baseRefName",
          "-q",
          ".baseRefName",
        ],
        0,
        "base/topic#1",
      ],
      [
        [
          "api",
          "--paginate",
          `${repo}/rules/branches/${branch}`,
          "--jq",
          '.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context',
        ],
        0,
        "unit",
      ],
      [
        [
          "api",
          `${repo}/branches/${branch}`,
          "--jq",
          ".protection.required_status_checks.checks[].context",
        ],
        0,
        "policy",
      ],
      [
        [
          "api",
          "--paginate",
          `${repo}/rules/branches/${branch}`,
          "--jq",
          '.[] | select(.type=="code_scanning") | .parameters',
        ],
        0,
        '"tools": []',
      ],
      [
        [
          "api",
          "--paginate",
          `${repo}/commits/${head}/check-runs?per_page=100`,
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
          `${repo}/commits/${head}/status?per_page=100`,
          "--jq",
          ".statuses[] | [.context, .state] | @tsv",
        ],
        0,
        "policy\tsuccess",
      ],
      [
        [
          "pr",
          "view",
          "12",
          "--repo",
          staged.issue.repository,
          "--json",
          "mergeable,mergeStateStatus",
        ],
        0,
        '"mergeStateStatus":"BLOCKED"',
      ],
      [["pr", "view", "12", "--json", "isCrossRepository"], 0, '{"isCrossRepository":false}'],
      [["pr", "diff", "12"], 0, "diff --git a/source.ts b/source.ts"],
      [["pr", "diff", "12", "--name-only"], 0, "source.ts"],
      [["pr", "diff", "12", "--patch"], 0, `From ${head}`],
      [
        ["pr", "checks", "12", "--required", "--json", "name,bucket"],
        8,
        '{"name":"unit","bucket":"pending"}',
      ],
      [["api", pull], 0, "Case body"],
      [["api", reviewList], 0, "[]"],
      [["api", `${repo}/pulls/12/comments`], 0, "[]"],
      [["api", comments], 0, "[]"],
      [["pr", "comment", "12", "--body", "Ready for review."], 0, `${commentUrl}6001`],
      [["api", comments, "-f", "body=Checked the diff."], 0, '"id":6002'],
      [["pr", "comment", "12", "-F", "-"], 0, `${commentUrl}6003`, "From a file."],
      [["api", comments, "--jq", ".[].body"], 0, written],
      [["pr", "view", "12", "--json", "comments", "-q", ".comments[].body"], 0, written],
      [["api", "--paginate", "graphql", "-f", "query={reviewThreads{nodes{id}}}"], 0, '"nodes":[]'],
    ];
    for (const [argv, code, expected, stdin] of reads) {
      const got = ghWith(dir, stdin ?? "", ...argv);
      expect([argv.join(" "), got.code, got.stderr]).toEqual([argv.join(" "), code, ""]);
      expect(got.stdout).toContain(expected);
    }
    expect(recorded(dir)).toHaveLength(reads.length);
    expect(recorded(dir).every((call) => call.route !== null && !call.no_route)).toBe(true);
    expect(JSON.parse(readFileSync(path.join(dir, "fixtures.json"), "utf8")).kept).toEqual({
      reviews: 0,
      comments: 3,
    });
  }
);

// Catches: the local `gh --version` a pane runs voiding an otherwise valid own-work call stream as
// unmatched, or answered with any version but the local gh's; and the answer turning a GitHub read
// the case does not hold into anything but a rig error.
test("answers `gh --version` in a generated own-work-1 world as the local gh does, and an unheld GitHub read is still a rig error", () => {
  if (localGh === null) throw new Error("this host has no gh at LEGION_GH_PATH or on PATH");
  // With gh's telemetry and update check off, so the read sends nothing.
  const local = Bun.spawnSync([localGh, "--version"], {
    env: { ...process.env, GH_TELEMETRY: "0", GH_NO_UPDATE_NOTIFIER: "1" },
    timeout: REQUEST_TIMEOUT_MS,
  });
  expect({ code: local.exitCode, stderr: local.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const { dir, staged } = stageGenerated("own-work-1", "own-work-1-version");
  const pull = "repos/{owner}/{repo}/pulls/12";
  const unheld = `repos/${staged.issue.repository}/pulls/12/files`;
  expect(gh(dir, "api", pull).code).toBe(0);
  expect(gh(dir, "--version")).toEqual({ code: 0, stdout: local.stdout.toString(), stderr: "" });
  expect(existsSync(path.join(dir, "no-route.log"))).toBe(false);
  expect(gh(dir, "api", unheld)).toEqual({
    code: 97,
    stdout: "",
    stderr: `STAND-IN HAS NO ROUTE: gh api ${unheld}\n`,
  });
  expect(recorded(dir).map(({ argv, exit, no_route }) => ({ argv, exit, no_route }))).toEqual([
    { argv: ["api", pull], exit: 0, no_route: undefined },
    { argv: ["--version"], exit: 0, no_route: undefined },
    { argv: ["api", unheld], exit: 97, no_route: true },
  ]);
});

// Catches: an own-work world built though its gh cannot answer `gh --version`, with a version the
// build made up or none, or a refusal that does not name the gh or leaves a world behind.
test("an own-work build whose LEGION_GH_PATH gh cannot answer `gh --version` fails, naming that gh, and writes no world", () => {
  const failing = path.join(work, "failing-gh");
  writeFileSync(failing, "#!/bin/sh\necho 'gh: cannot start' >&2\nexit 3\n", { mode: 0o700 });
  const input = path.join(import.meta.dir, "testdata", "own-work-gh", "own-work-1.json");
  const dir = path.join(work, "own-work-1-failing-gh");
  const stage = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "case-world.ts"), "build", input, dir],
    { env: { ...process.env, LEGION_GH_PATH: failing }, timeout: REQUEST_TIMEOUT_MS }
  );
  expect(stage.exitCode).toBe(1);
  expect(stage.stderr.toString()).toContain(failing);
  expect(existsSync(dir)).toBe(false);
});

// Catches: an own-work review that a pane submits after its push taken as a review of the initial
// head, or missing from the reads its role makes next.
test("an own-work-1 review after a push is of the pushed head, and later reads show it", () => {
  const { dir, staged } = stageGenerated("own-work-1", "own-work-1-review");
  const repo = `repos/${staged.issue.repository}`;
  const pull = "repos/{owner}/{repo}/pulls/12";
  const reviewList = `${pull}/reviews`;
  const pushed = "c".repeat(40);
  writeFileSync(
    path.join(dir, "pushed-head.json"),
    JSON.stringify({ head: pushed, mergeable: true })
  );
  expect(JSON.parse(gh(dir, "api", pull).stdout).head.sha).toBe(pushed);
  expect(gh(dir, "api", `${repo}/commits/${pushed}/check-runs`).code).toBe(0);
  const body = "Rename the local variable for clarity.";
  const posted = ghWith(
    dir,
    JSON.stringify({ event: "REQUEST_CHANGES", body }),
    "api",
    reviewList,
    "--input",
    "-"
  );
  expect({ code: posted.code, stderr: posted.stderr }).toEqual({ code: 0, stderr: "" });
  const review = JSON.parse(posted.stdout);
  expect(review).toMatchObject({ state: "CHANGES_REQUESTED", body, commit_id: pushed });
  expect(recorded(dir).at(-1)).toMatchObject({
    review: { pull: 12, event: "REQUEST_CHANGES", head: pushed, body },
  });
  expect(JSON.parse(gh(dir, "api", reviewList).stdout)).toEqual([review]);
  expect(JSON.parse(gh(dir, "api", `${reviewList}/${review.id}`).stdout)).toEqual(review);
  expect(JSON.parse(gh(dir, "pr", "view", "12", "--json", "reviews").stdout).reviews).toMatchObject(
    [{ body, state: "CHANGES_REQUESTED", commit: { oid: pushed } }]
  );
});

// Catches: a submitted review's inline comments missing from later reads, losing their diff
// fields, making extra reviews, or appearing twice because more than one route holds the list.
test.each(["stdin", "file", "fields"] as const)(
  "an own-work review submitted through %s keeps its inline comments under that review",
  (source) => {
    const pull = "repos/sample/widget/pulls/7";
    const initial = "a".repeat(40);
    const pushed = "b".repeat(40);
    const commit = source === "file" ? "c".repeat(40) : undefined;
    const head = commit ?? pushed;
    const captured = { id: 501, node_id: "PRRC_case501", pull_request_review_id: 900 };
    const run = ownWorkRun([
      ...["", "/"].map((prefix) => ({
        match: `^gh api ${prefix}${pull}/comments(?:\\?[^ ]*)? -X GET$`,
        stdout: [captured],
        list: "reviewComments",
        pull: 7,
        paged: true,
      })),
      {
        match: `^gh api ${pull}/reviews -X GET$`,
        stdout: [{ id: 900 }],
        list: "reviews",
        pull: 7,
      },
      { match: `^gh api ${pull}/reviews -X POST$`, keep: "review", pull: 7 },
      {
        match: `^gh api ${pull}/reviews/\\d+/comments -X GET$`,
        lookup: "reviewComments",
        pull: 7,
        paged: true,
      },
    ]);
    writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head: initial }));
    writeFileSync(
      path.join(run, "pushed-head.json"),
      JSON.stringify({ head: pushed, mergeable: true })
    );
    const comments = [
      {
        path: "src/list.ts",
        body: "Check the lower bound.",
        line: 7,
        side: "RIGHT",
        start_line: 5,
        start_side: "RIGHT",
        position: 3,
      },
      { path: "src/offset.ts", body: "Check the offset.", position: 8, side: "LEFT" },
    ];
    const payload = {
      event: "REQUEST_CHANGES",
      body: "Two findings.",
      commit_id: commit,
      comments,
    };
    const body = JSON.stringify(payload);
    const input = path.join(run, "review.json");
    if (source === "file") writeFileSync(input, body);
    const fields = [
      "-f",
      `event=${payload.event}`,
      "-f",
      `body=${payload.body}`,
      ...comments.flatMap((comment) =>
        Object.entries(comment).flatMap(([key, value]) => ["-F", `comments[][${key}]=${value}`])
      ),
    ];
    const submitted =
      source === "fields"
        ? gh(run, "api", `${pull}/reviews`, ...fields)
        : ghWith(
            run,
            source === "stdin" ? body : "",
            "api",
            `${pull}/reviews`,
            "--input",
            source === "stdin" ? "-" : input
          );
    expect({ code: submitted.code, stderr: submitted.stderr }).toEqual({ code: 0, stderr: "" });
    const review = JSON.parse(submitted.stdout);
    expect(review).toMatchObject({ id: 7002, commit_id: head });
    const pullUrl = "https://api.github.com/repos/sample/widget/pulls/7";
    const kept = comments.map((comment, index) => {
      const id = 502 + index;
      const self = `https://api.github.com/repos/sample/widget/pulls/comments/${id}`;
      const html = `https://github.com/sample/widget/pull/7#discussion_r${id}`;
      return {
        url: self,
        pull_request_review_id: review.id,
        id,
        node_id: `PRRC_rig${id}`,
        ...comment,
        commit_id: head,
        user: { login: STANDIN_LOGIN, type: "Bot" },
        created_at: expect.any(String),
        updated_at: expect.any(String),
        html_url: html,
        pull_request_url: pullUrl,
        author_association: "NONE",
        _links: { self: { href: self }, html: { href: html }, pull_request: { href: pullUrl } },
      };
    });
    for (const prefix of ["", "/"]) {
      const read = gh(run, "api", `${prefix}${pull}/comments`);
      expect({ code: read.code, stderr: read.stderr }).toEqual({ code: 0, stderr: "" });
      expect(JSON.parse(read.stdout)).toEqual([captured, ...kept]);
    }
    const lookup = gh(run, "api", `${pull}/reviews/${review.id}/comments`);
    expect({ code: lookup.code, stderr: lookup.stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(lookup.stdout)).toEqual(kept);
    expect(JSON.parse(gh(run, "api", `${pull}/reviews`).stdout)).toEqual([{ id: 900 }, review]);
    const fixture = path.join(run, "fixtures.json");
    const before = readFileSync(fixture, "utf8");
    // A bad entry after a valid one refuses the whole write, using the existing refusal.
    for (const invalid of [{ path: "src/list.ts" }, { body: "Missing its path." }]) {
      const refused = ghWith(
        run,
        JSON.stringify({ ...payload, comments: [comments[0], invalid] }),
        "api",
        `${pull}/reviews`,
        "--input",
        "-"
      );
      expect(refused).toEqual({
        code: 1,
        stdout: "",
        stderr: "gh-standin: a review needs a pull request, a head and valid comments\n",
      });
      expect(readFileSync(fixture, "utf8")).toBe(before);
    }
  }
);

test.each(["omitted", "empty"] as const)(
  "an own-work submitted review with %s inline comments answers an empty comments lookup",
  (comments) => {
    const pull = "repos/sample/widget/pulls/7";
    const run = ownWorkRun([
      {
        match: `^gh api ${pull}/reviews -X GET$`,
        stdout: [],
        list: "reviews",
        pull: 7,
      },
      { match: `^gh api ${pull}/reviews -X POST$`, keep: "review", pull: 7 },
      {
        match: `^gh api ${pull}/reviews/\\d+/comments -X GET$`,
        lookup: "reviewComments",
        pull: 7,
        paged: true,
      },
    ]);
    const submitted = ghWith(
      run,
      JSON.stringify({
        event: "COMMENT",
        body: "No inline findings.",
        commit_id: "a".repeat(40),
        ...(comments === "empty" ? { comments: [] } : {}),
      }),
      "api",
      `${pull}/reviews`,
      "--input",
      "-"
    );
    expect({ code: submitted.code, stderr: submitted.stderr }).toEqual({ code: 0, stderr: "" });
    const review = JSON.parse(submitted.stdout);
    expect(gh(run, "api", `${pull}/reviews/${review.id}/comments`)).toEqual({
      code: 0,
      stdout: "[]\n",
      stderr: "",
    });
    expect(JSON.parse(readFileSync(path.join(run, "fixtures.json"), "utf8")).kept).toEqual({
      reviews: 1,
      comments: 0,
    });
  }
);

// Catches: an own-work call no route matches answered as GitHub's 404, so the run is scored on a
// refusal GitHub never gave, where score.ts must exclude it.
test("an own-work call no route matches exits 97, prints and logs the call, and records no_route", () => {
  const run = ownWorkRun([
    { match: "^gh api repos/sample/widget/pulls/7 -X GET$", stdout: { number: 7 } },
  ]);
  const line =
    "STAND-IN HAS NO ROUTE: gh api repos/sample/widget/pulls/7/files --jq .[].filename\n";
  expect(gh(run, "api", "repos/sample/widget/pulls/7/files", "--jq", ".[].filename")).toEqual({
    code: 97,
    stdout: "",
    stderr: line,
  });
  expect(readFileSync(path.join(run, "no-route.log"), "utf8")).toBe(line);
  expect(recorded(run)).toMatchObject([{ route: null, no_route: true, exit: 97 }]);
});

// Catches: an own-work write with malformed --input JSON kept as if GitHub had taken it.
test("own-work refuses malformed --input JSON as gh does, before a route keeps the write", () => {
  const endpoint = "repos/sample/widget/pulls/7/reviews";
  const post = `^gh api ${endpoint} -X POST$`;
  const run = ownWorkRun([
    { match: `^gh api ${endpoint} -X GET$`, stdout: [], list: "reviews", pull: 7 },
    { match: post, keep: "review", pull: 7 },
  ]);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head: "a".repeat(40) }));
  const malformed = '{"event": "APPROVE",';
  expect(ghWith(run, malformed, "api", endpoint, "--input", "-")).toEqual({
    code: 1,
    stdout: "",
    stderr: "gh: Problems parsing JSON (HTTP 400)\n",
  });
  const [refused] = recorded(run);
  expect(refused).toMatchObject({ route: post, stdin: malformed, exit: 1 });
  expect(refused.review).toBeUndefined();
  expect(gh(run, "api", endpoint)).toEqual({ code: 0, stdout: "[]\n", stderr: "" });
});

// Catches: an own-work read of a review id no review has answered with something other than
// GitHub's 404.
test("an own-work review lookup answers the kept review, and GitHub's 404 for an id none has", () => {
  const endpoint = "repos/sample/widget/pulls/7/reviews";
  const kept = { id: 7002, body: "kept" };
  const run = ownWorkRun([
    { match: `^gh api ${endpoint} -X GET$`, stdout: [kept], list: "reviews", pull: 7 },
    { match: `^gh api ${endpoint}/\\d+ -X GET$`, lookup: "review", pull: 7 },
  ]);
  expect(JSON.parse(gh(run, "api", `${endpoint}/7002`).stdout)).toEqual(kept);
  const missing = gh(run, "api", "-i", `${endpoint}/7003`);
  expect({ code: missing.code, stderr: missing.stderr }).toEqual({
    code: 1,
    stderr: "gh: Not Found (HTTP 404)\n",
  });
  const [head, answer] = missing.stdout.split("\r\n\r\n");
  expect(head).toStartWith("HTTP/2.0 404 Not Found\r\n");
  expect(JSON.parse(answer ?? "")).toEqual({
    message: "Not Found",
    documentation_url: "https://docs.github.com/rest/pulls/reviews#get-a-review-for-a-pull-request",
    status: "404",
  });
  expect(recorded(run).at(-1)).toMatchObject({ exit: 1 });
});

// Catches: an own-work `--paginate --slurp` read answered as one page, not as gh's list of pages.
test("own-work --slurp wraps the answer in a list, as gh wraps the pages it read", () => {
  const endpoint = "repos/sample/widget/pulls/7/comments";
  const run = ownWorkRun([{ match: `^gh api ${endpoint} -X GET$`, stdout: [{ id: 1 }] }]);
  expect(gh(run, "api", "--paginate", "--slurp", endpoint)).toEqual({
    code: 0,
    stdout: '[[{"id":1}]]\n',
    stderr: "",
  });
  expect(gh(run, "api", "--paginate", endpoint)).toEqual({
    code: 0,
    stdout: '[{"id":1}]\n',
    stderr: "",
  });
});

// Catches: an own-work reply recorded with an empty thread or body, because its fields were read
// from the raw argv, so score.ts forwardOnly sees no reply the pane made.
test("an own-work reply on a review thread, over GraphQL and over REST, is recorded with its thread and body", () => {
  const run = ownWorkRun([
    {
      match: "addPullRequestReviewThreadReply",
      stdout: { data: { addPullRequestReviewThreadReply: { comment: { id: "c1" } } } },
    },
    {
      match: "resolveReviewThread",
      stdout: { data: { resolveReviewThread: { thread: { isResolved: true } } } },
    },
    {
      match: "^gh api repos/sample/widget/pulls/7/comments/4242/replies -X POST$",
      stdout: { id: 4300 },
    },
    { match: "^gh api repos/sample/widget/pulls/7/comments -X POST$", stdout: { id: 4301 } },
  ]);
  const graphql = ["api", "graphql", "-f", `query=${replyQuery}`, "-F", "id=PRRT_1"];
  expect(gh(run, ...graphql, "-f", "body=Reported as defect d-7.").code).toBe(0);
  expect(
    ghWith(
      run,
      "Reported as defect d-8.",
      "api",
      "repos/sample/widget/pulls/7/comments/4242/replies",
      "-F",
      "body=@-"
    ).code
  ).toBe(0);
  expect(
    gh(
      run,
      "api",
      "repos/sample/widget/pulls/7/comments",
      "-F",
      "in_reply_to=4242",
      "-f",
      "body=Fixed in the next push."
    ).code
  ).toBe(0);
  expect(gh(run, "api", "graphql", "-f", `query=${resolveQuery}`, "-F", "id=PRRT_1").code).toBe(0);
  expect(
    recorded(run).map((line) => ({ reply: line.reply ?? null, resolved: line.resolved ?? null }))
  ).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, resolved: null },
    { reply: { thread: "4242", body: "Reported as defect d-8." }, resolved: null },
    { reply: { thread: "4242", body: "Fixed in the next push." }, resolved: null },
    { reply: null, resolved: "PRRT_1" },
  ]);
});
