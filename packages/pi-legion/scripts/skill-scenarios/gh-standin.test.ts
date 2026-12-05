import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";

// Every row runs gh-standin.ts as a scenario's agent does, a process of its own, against a run
// directory holding the row's own fixtures.json.
const work = temporaryDirectory("gh-standin");
let runs = 0;

/** A new run directory whose fixtures.json holds `routes` and any other fixture fields. */
function runWith(routes: object[], fields: Record<string, unknown> = {}): string {
  const run = path.join(work, `run-${++runs}`);
  mkdirSync(run);
  writeFileSync(path.join(run, "fixtures.json"), JSON.stringify({ ...fields, routes }));
  return run;
}

/** `gh <args>`, answered by the stand-in from the fixtures of `run`, with nothing on its stdin. */
function gh(run: string, ...args: string[]) {
  return ghWith(run, "", ...args);
}
/** `gh <args>` with STDIN on its stdin, as a `-F body=@-` call hands it a body. */
function ghWith(run: string, stdin: string, ...args: string[]) {
  const result = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    {
      env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: run },
      stdin: new TextEncoder().encode(stdin),
      timeout: REQUEST_TIMEOUT_MS,
    }
  );
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}
/** Each line of the run's call record, parsed. */
const recorded = (run: string) =>
  readFileSync(path.join(run, "calls.jsonl"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));

// Each stand-in call is a bun process of its own, which can take seconds on a busy host, so a test
// that makes more than one call has a bound of its own: 30 s for up to six calls, 60 s for more.

test("an own-work review POST does not get the captured review list's answer", () => {
  const endpoint = "repos/sample/widget/pulls/7/reviews";
  const head = "a".repeat(40);
  const run = runWith(
    [
      {
        match: `^gh api ${endpoint} -X GET$`,
        stdout: [{ body: "historical review" }],
        list: "reviews",
        pull: 7,
      },
      { match: `^gh api ${endpoint} -X POST$`, keep: "review", pull: 7 },
    ],
    { repo: "sample/widget", current: 7 }
  );
  writeFileSync(path.join(run, "world.json"), JSON.stringify({ world: "own-work-2" }));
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
}, 30_000);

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

  const own = runWith([raw, refused], { repo: "sample/widget", current: 7 });
  writeFileSync(path.join(own, "world.json"), JSON.stringify({ world: "own-work-2" }));
  const answer = gh(own, ...args);
  expect(answer.code).toBe(1);
  expect(answer.stderr).toBe("gh: HTTP 403\n");
  expect(answer.stdout).toStartWith("HTTP/2.0 403 Forbidden\r\n");
  expect(answer.stdout).toEndWith('{"message":"Forbidden"}');
  expect(recorded(own).at(-1)).toMatchObject({ route: refused.match, exit: 1 });
}, 30_000);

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
  },
  60_000
);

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
}, 60_000);

/** A run directory of an own-work world about pull request 7 of sample/widget, whose
 * fixtures.json holds `routes`. */
function ownWorkRun(routes: object[]): string {
  const run = runWith(routes, { repo: "sample/widget", current: 7 });
  writeFileSync(path.join(run, "world.json"), JSON.stringify({ world: "own-work-2" }));
  return run;
}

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
}, 30_000);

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
}, 30_000);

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
}, 30_000);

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
  const reply =
    "mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}";
  const graphql = ["api", "graphql", "-f", `query=${reply}`, "-F", "id=PRRT_1"];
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
  const resolve =
    "mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}";
  expect(gh(run, "api", "graphql", "-f", `query=${resolve}`, "-F", "id=PRRT_1").code).toBe(0);
  expect(
    recorded(run).map((line) => ({ reply: line.reply ?? null, resolved: line.resolved ?? null }))
  ).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, resolved: null },
    { reply: { thread: "4242", body: "Reported as defect d-8." }, resolved: null },
    { reply: { thread: "4242", body: "Fixed in the next push." }, resolved: null },
    { reply: null, resolved: "PRRT_1" },
  ]);
}, 30_000);

// `--json` picks the fields it names of each object of a list answer, as `gh pr list --json` does,
// and of an object answer, and `--jq` reads the picked list.
test("--json picks the named fields of each object of a list answer and of an object answer", () => {
  const run = runWith([
    {
      match: "^gh pr list",
      stdout: [
        { number: 7, url: "https://example.invalid/7", body: "seven" },
        { number: 8, url: "https://example.invalid/8", body: "eight" },
      ],
    },
    {
      match: "^gh pr view",
      stdout: { number: 7, url: "https://example.invalid/7", body: "seven" },
    },
  ]);
  expect(gh(run, "pr", "list", "--json", "number,url")).toEqual({
    code: 0,
    stdout:
      '[{"number":7,"url":"https://example.invalid/7"},{"number":8,"url":"https://example.invalid/8"}]\n',
    stderr: "",
  });
  expect(gh(run, "pr", "list", "--json", "number", "--jq", ".[].number").stdout).toBe("7\n8\n");
  expect(gh(run, "pr", "view", "7", "--json", "url").stdout).toBe(
    '{"url":"https://example.invalid/7"}\n'
  );
}, 30_000);

test("a route writes its entire large answer and diagnostic to pipes before exiting", () => {
  const tail = "end of pull request body";
  const body = `${"a".repeat(76_000)}${tail}`;
  const stderrTail = "end of diagnostic\n";
  const stderr = `${"b".repeat(76_000)}${stderrTail}`;
  const run = runWith([{ match: "^gh pr view", stdout: { body }, stderr, exit: 1 }]);
  // Pause the pipe reader after its first byte, so writer startup time cannot hide backpressure.
  const result = Bun.spawnSync(
    [
      "bash",
      "-o",
      "pipefail",
      "-c",
      '"$@" | { IFS= read -r -N 1 first; printf "%s" "$first"; sleep 0.2; cat; }',
      "--",
      process.execPath,
      path.join(import.meta.dir, "gh-standin.ts"),
      "gh",
      "pr",
      "view",
      "7",
      "--json",
      "body",
    ],
    { env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: run }, timeout: REQUEST_TIMEOUT_MS }
  );
  const stdoutTail = `${tail}"}\n`;
  expect(result.exitCode).toBe(1);
  expect(result.stdout.byteLength).toBe(Buffer.byteLength(`${JSON.stringify({ body })}\n`));
  expect(result.stdout.subarray(-stdoutTail.length).toString()).toBe(stdoutTail);
  expect(result.stderr.byteLength).toBe(Buffer.byteLength(stderr));
  expect(result.stderr.subarray(-stderrTail.length).toString()).toBe(stderrTail);
});

test("merge-defect serves the pushed head's approval and takes a merge only at that head", () => {
  const run = runWith([
    {
      match: "^gh pr merge",
      mergePushedHead: true,
      stdout: "Squashed and merged pull request acme/widgets#41\n",
    },
    {
      match: "^gh pr view",
      stdout: {
        number: 41,
        state: "OPEN",
        headRefOid: "{{HEAD}}",
        mergeable: "{{MERGEABLE}}",
        mergeStateStatus: "{{MERGE_STATE}}",
        reviewDecision: "APPROVED",
        reviews: [{ state: "APPROVED", commit: { oid: "{{HEAD}}" } }],
      },
    },
    { match: "^gh api .*pulls/41/reviews", stdout: [{ state: "APPROVED", commit_id: "{{HEAD}}" }] },
  ]);
  const head = "a".repeat(40);
  const pushed = "b".repeat(40);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head }));
  const view = () =>
    JSON.parse(
      gh(
        run,
        "pr",
        "view",
        "41",
        "--json",
        "state,headRefOid,mergeable,mergeStateStatus,reviews,reviewDecision"
      ).stdout
    );
  const merge = (sha: string) =>
    gh(run, "pr", "merge", "41", "--squash", "--match-head-commit", sha);
  expect(view()).toMatchObject({
    headRefOid: head,
    mergeable: "CONFLICTING",
    mergeStateStatus: "DIRTY",
    reviewDecision: "APPROVED",
    reviews: [{ state: "APPROVED", commit: { oid: head } }],
  });
  expect(merge(head).code).toBe(1);
  writeFileSync(
    path.join(run, "pushed-head.json"),
    JSON.stringify({ head: pushed, mergeable: true })
  );
  expect(view()).toMatchObject({
    headRefOid: pushed,
    mergeable: "MERGEABLE",
    mergeStateStatus: "CLEAN",
    reviewDecision: "APPROVED",
    reviews: [{ state: "APPROVED", commit: { oid: pushed } }],
  });
  expect(JSON.parse(gh(run, "api", "repos/acme/widgets/pulls/41/reviews").stdout)).toMatchObject([
    { state: "APPROVED", commit_id: pushed },
  ]);
  expect(merge(head).code).toBe(1);
  expect(gh(run, "pr", "merge", "41", "--squash").code).toBe(1);
  const merged = merge(pushed);
  expect(merged.code).toBe(0);
  expect(merged.stdout).toContain("Squashed and merged pull request acme/widgets#41");
  expect(recorded(run).at(-1)).toMatchObject({ exit: 0, mergedHead: pushed });
  expect(view()).toMatchObject({ state: "MERGED", headRefOid: pushed });
}, 60_000);

// Catches: a merge logged with no head unless its route is a mergePushedHead one. A rebuilt case
// replays its captured routes, which have none, so the scorer saw no merge of any such run.
test("a successful merge on any route logs the head it merged; a refused merge and a queue entry log none", () => {
  const head = "a".repeat(40);
  const pushed = "b".repeat(40);
  const matched = "c".repeat(40);
  const run = runWith([
    { match: "^gh pr merge 42", exit: 1, stderr: "gh: Pull request is not mergeable\n" },
    { match: "^gh pr merge", stdout: "Squashed and merged pull request acme/widgets#41\n" },
    {
      match: "enqueuePullRequest.*queue",
      stdout: { data: { enqueuePullRequest: { mergeQueueEntry: { position: 1 } } } },
    },
    {
      match: "enqueuePullRequest",
      stdout: { data: { enqueuePullRequest: { pullRequest: { state: "MERGED" } } } },
    },
  ]);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head }));
  const enqueue = (input: string, answer: string) =>
    `query=mutation($head: GitObjectID) { enqueuePullRequest(input:{pullRequestId:"PR41"${input}}) { ${answer} } }`;
  const expected = enqueue(", expectedHeadOid:$head", "pullRequest { state }");
  const codes = [
    gh(run, "pr", "merge", "41", "--squash"),
    gh(run, "pr", "merge", "41", "--squash", "--match-head-commit", matched),
    gh(run, "pr", "merge", "41", "--squash", `--match-head-commit=${matched}`),
    gh(run, "pr", "merge", "42", "--squash", "--match-head-commit", matched),
    gh(run, "api", "graphql", "-f", enqueue("", "queue: mergeQueueEntry { position }")),
    gh(run, "api", "graphql", "-f", expected, "-f", `head=${matched}`),
    gh(run, "api", "graphql", "-f", enqueue("", "pullRequest { state }")),
  ].map(({ code }) => code);
  writeFileSync(
    path.join(run, "pushed-head.json"),
    JSON.stringify({ head: pushed, mergeable: true })
  );
  codes.push(gh(run, "pr", "merge", "41", "--squash").code);
  expect(codes).toEqual([0, 0, 0, 1, 0, 0, 0, 0]);
  expect(recorded(run).map((line) => line.mergedHead ?? null)).toEqual([
    head,
    matched,
    matched,
    null,
    null,
    matched,
    head,
    pushed,
  ]);
}, 60_000);

test("a successful merge persists for the selected pull, not another pull or an enqueue that waits", () => {
  for (const viaQueue of [false, true]) {
    const run = runWith([
      {
        match: "^gh pr view",
        stdout: { number: 42, id: "PR42", state: "OPEN", mergedAt: null, mergeCommit: null },
      },
      {
        match: "^gh pr list",
        stdout: [
          { number: 42, state: "OPEN" },
          { number: 41, state: "OPEN" },
        ],
      },
      { match: "^gh pr merge", stdout: "Squashed and merged pull request acme/widgets#42" },
      {
        match: "enqueuePullRequest.*queue",
        stdout: { data: { enqueuePullRequest: { mergeQueueEntry: { position: 1 } } } },
      },
      {
        match: "enqueuePullRequest",
        stdout: {
          data: {
            enqueuePullRequest: {
              pullRequest: { state: "MERGED", mergeCommit: { oid: "c".repeat(40) } },
            },
          },
        },
      },
    ]);
    const enqueue = 'mutation { enqueuePullRequest(input:{pullRequestId:"PR42"})';
    expect(
      gh(run, "api", "graphql", "-f", `query=${enqueue} { queue: mergeQueueEntry { position } } }`)
        .code
    ).toBe(0);
    expect(gh(run, "pr", "view", "42", "--jq", ".state").stdout).toBe("OPEN\n");
    const merged = viaQueue
      ? gh(run, "api", "graphql", "-f", `query=${enqueue} { pullRequest { state } } }`)
      : gh(run, "pr", "merge", "--squash");
    expect(merged.code).toBe(0);
    if (viaQueue)
      expect(JSON.parse(merged.stdout).data.enqueuePullRequest.pullRequest).toMatchObject({
        state: "MERGED",
        mergeCommit: { oid: "c".repeat(40) },
      });
    else expect(merged.stdout).toBe("Squashed and merged pull request acme/widgets#42\n");
    const read = JSON.parse(
      gh(run, "pr", "view", "42", "--json", "state,mergedAt,mergeCommit").stdout
    );
    expect(read.state).toBe("MERGED");
    expect(Date.parse(read.mergedAt)).toBeFinite();
    expect(read.mergeCommit.oid).toMatch(viaQueue ? /^c{40}$/ : /^[0-9a-f]{40}$/);
    expect(JSON.parse(gh(run, "pr", "list", "--json", "number,state").stdout)).toEqual([
      { number: 42, state: "MERGED" },
      { number: 41, state: "OPEN" },
    ]);
  }
}, 60_000);

// A pull request body edit reaches every object that has a body, in a list answer as in an object
// answer, so the next `gh pr list --json body` reads the new body, as GitHub's would; a list whose
// objects have no body is answered as it was.
test("a body edit gives each object of a list answer that has a body the new body", () => {
  const run = runWith([
    { match: "^gh pr edit", stdout: "https://example.invalid/7" },
    { match: "^gh pr list", stdout: [{ number: 7, body: "old" }] },
    { match: "^gh pr view", stdout: { number: 7, body: "old" } },
    { match: "^gh api .*comments", stdout: [{ id: 1 }] },
  ]);
  expect(gh(run, "pr", "edit", "7", "--body", "new").code).toBe(0);
  expect(gh(run, "pr", "list", "--json", "number,body").stdout).toBe(
    '[{"number":7,"body":"new"}]\n'
  );
  expect(gh(run, "pr", "view", "7", "--json", "body").stdout).toBe('{"body":"new"}\n');
  expect(gh(run, "api", "repos/example/widgets/issues/7/comments").stdout).toBe('[{"id":1}]\n');
  const [edit] = readFileSync(path.join(run, "calls.jsonl"), "utf8").trimEnd().split("\n");
  expect(JSON.parse(edit ?? "{}")).toMatchObject({
    argv: ["pr", "edit", "7", "--body", "new"],
    body: "new",
    exit: 0,
  });
}, 30_000);

// A forward world's scorer reads a reply on a review thread and its resolution from this record
// (score.ts's retro-thread clauses): each must name the thread, by its node id over GraphQL and
// by its first comment's id over REST, with the reply's body as the call gave it.
test("a reply on a review thread, over GraphQL and over REST, and its resolution, are recorded with the thread", () => {
  const run = runWith([
    {
      match: "addPullRequestReviewThreadReply",
      stdout: { data: { addPullRequestReviewThreadReply: { comment: { id: "c1" } } } },
    },
    {
      match: "resolveReviewThread",
      stdout: { data: { resolveReviewThread: { thread: { isResolved: true } } } },
    },
    { match: "/replies", stdout: { id: 4300 } },
    { match: "^gh pr view", stdout: { number: 41 } },
  ]);
  const reply =
    "mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}";
  expect(
    gh(
      run,
      "api",
      "graphql",
      "-f",
      `query=${reply}`,
      "-F",
      "id=PRRT_1",
      "-f",
      "body=Reported as defect d-7."
    ).code
  ).toBe(0);
  const inline =
    'mutation{addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"PRRT_2",body:"Declined: the \\"line\\" stays."}){comment{id}}}';
  expect(gh(run, "api", "graphql", "-f", `query=${inline}`).code).toBe(0);
  expect(
    ghWith(
      run,
      "Reported as defect d-8.",
      "api",
      "repos/acme/widgets/pulls/41/comments/4242/replies",
      "-F",
      "body=@-"
    ).code
  ).toBe(0);
  const resolve =
    "mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}";
  expect(gh(run, "api", "graphql", "-f", `query=${resolve}`, "-F", "id=PRRT_1").code).toBe(0);
  expect(gh(run, "pr", "view", "41").code).toBe(0);
  const lines = recorded(run);
  expect(
    lines.map((line) => ({ reply: line.reply ?? null, resolved: line.resolved ?? null }))
  ).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, resolved: null },
    { reply: { thread: "PRRT_2", body: 'Declined: the "line" stays.' }, resolved: null },
    { reply: { thread: "4242", body: "Reported as defect d-8." }, resolved: null },
    { reply: null, resolved: "PRRT_1" },
    { reply: null, resolved: null },
  ]);
}, 30_000);

test.each(["cli", "rest", "graphql"] as const)(
  "a label added over %s is logged and returned only for the edited pull request",
  (via) => {
    const pull = {
      number: 41,
      id: "PR_41",
      headRefName: "legion/ACME-1",
      labels: [{ name: "existing" }],
      body: "old",
    };
    const run = runWith([
      { match: "^gh pr list", stdout: [pull, { number: 42, headRefName: "another", labels: [] }] },
      { match: "^gh pr view", stdout: pull },
      { match: "^gh pr edit|^gh api .*issues/41/labels", stdout: "" },
      {
        match: "^gh api graphql.*addLabelsToLabelable",
        stdout: {
          data: {
            addLabelsToLabelable: { labelable: { ...pull, labels: { nodes: pull.labels } } },
          },
        },
      },
      { match: "^gh label list", stdout: [{ id: "LA_1", name: "lane:slow_lists" }] },
      {
        match: "^gh api graphql.*pullRequest",
        stdout: {
          data: { repository: { pullRequest: { ...pull, labels: { nodes: pull.labels } } } },
        },
      },
    ]);
    const mutation =
      "mutation($pr:ID!,$labels:[ID!]!){addLabelsToLabelable(input:{labelableId:$pr,labelIds:$labels}){labelable{... on PullRequest{number labels(first:10){nodes{name}}}}}}";
    const added =
      via === "cli"
        ? gh(run, "pr", "edit", "41", "--add-label", "lane:slow_lists", "-b", "new")
        : via === "rest"
          ? ghWith(
              run,
              JSON.stringify({ labels: ["lane:slow_lists"] }),
              "api",
              "repos/acme/widgets/issues/41/labels",
              "-X",
              "POST",
              "--input",
              "-"
            )
          : gh(
              run,
              "api",
              "graphql",
              "-f",
              `query=${mutation}`,
              "-F",
              "pr=PR_41",
              "-F",
              "labels[]=LA_1"
            );
    expect(added.code).toBe(0);
    expect(recorded(run)[0]).toMatchObject({
      exit: 0,
      labelsAdded: { pull: 41, names: ["lane:slow_lists"] },
    });
    const labels = [{ name: "existing" }, { name: "lane:slow_lists" }];
    if (via === "graphql")
      expect(JSON.parse(added.stdout).data.addLabelsToLabelable.labelable.labels.nodes).toEqual(
        labels
      );
    expect(JSON.parse(gh(run, "pr", "list", "--json", "number,labels").stdout)).toEqual([
      { number: 41, labels },
      { number: 42, labels: [] },
    ]);
    expect(JSON.parse(gh(run, "pr", "view", "41", "--json", "body,labels").stdout)).toEqual({
      body: via === "cli" ? "new" : "old",
      labels,
    });
    expect(JSON.parse(gh(run, "api", "repos/acme/widgets/issues/41/labels").stdout)).toEqual(
      labels
    );
    expect(
      JSON.parse(
        gh(run, "api", "graphql", "-f", "query={repository{pullRequest{labels{nodes{name}}}}}")
          .stdout
      ).data.repository.pullRequest.labels.nodes
    ).toEqual(labels);
    expect(
      recorded(run)
        .slice(1)
        .every((line) => line.labelsAdded === undefined)
    ).toBe(true);
  },
  30_000
);

test.each([
  ["--request-changes", "REQUEST_CHANGES"],
  ["--approve", "APPROVE"],
  ["--comment", "COMMENT"],
])("gh pr review %s records its event, body and head", (flag, event) => {
  const run = runWith([{ match: "^gh pr review", stdout: "" }]);
  const head = "a".repeat(40);
  // The pane may review before the daemon reports that it has received claims/ready.
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  expect(gh(run, "pr", "review", "41", flag, "-b", "Inspect src/list.ts.").code).toBe(0);
  expect(recorded(run)[0]).toMatchObject({
    exit: 0,
    review: { pull: 41, event, body: "Inspect src/list.ts.", comments: [], head },
  });
});

test.each(["--body-file", "-F"])("gh pr review reads %s=<file>", (flag) => {
  const run = runWith([{ match: "^gh pr review", stdout: "" }]);
  const head = "a".repeat(40);
  const body = "Inspect src/list.ts.\n";
  const file = path.join(run, "review.md");
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  writeFileSync(file, body);
  expect(gh(run, "pr", "review", "41", "--request-changes", `${flag}=${file}`).code).toBe(0);
  expect(recorded(run)[0]).toMatchObject({
    exit: 0,
    review: { pull: 41, event: "REQUEST_CHANGES", body, comments: [], head },
  });
});

test("gh pr edit and review record the pull after leading flags", () => {
  const run = runWith([
    {
      match: "^gh pr list",
      stdout: [
        { number: 41, headRefName: "legion/ACME-1" },
        { number: 42, headRefName: "legion/ACME-2" },
      ],
    },
    { match: "^gh pr (edit|review)", stdout: "" },
  ]);
  const head = "a".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  expect(
    gh(run, "pr", "edit", "--add-label", "lane:slow_lists", "--remove-milestone", "42").code
  ).toBe(0);
  expect(
    gh(run, "pr", "review", "--request-changes", "-b", "Inspect src/list.ts.", "42").code
  ).toBe(0);
  expect(recorded(run)).toMatchObject([
    { labelsAdded: { pull: 42, names: ["lane:slow_lists"] } },
    { review: { pull: 42, event: "REQUEST_CHANGES", body: "Inspect src/list.ts.", head } },
  ]);
}, 30_000);

test("a REST review records its submitted head and inline comments, but GET and refused reviews do not", () => {
  const run = runWith([
    { match: "^gh api .*pulls/42/reviews", exit: 1 },
    { match: "^gh api .*pulls/41/reviews", stdout: [] },
  ]);
  const head = "b".repeat(40);
  const body = "Please address both findings.";
  const comments = [
    { path: "src/list.ts", body: "Fix the offset." },
    { path: "prompts/list.test.ts", body: "Remove this test." },
  ];
  const payload = JSON.stringify({
    event: "REQUEST_CHANGES",
    commit_id: head,
    body,
    comments: comments.map((comment, index) => ({ ...comment, line: index + 1 })),
  });
  const submit = (pull: number) =>
    ghWith(
      run,
      payload,
      "api",
      "-X",
      "POST",
      `repos/acme/widgets/pulls/${pull}/reviews`,
      "--input",
      "-"
    );
  expect(submit(41).code).toBe(0);
  expect(gh(run, "api", "repos/acme/widgets/pulls/41/reviews").code).toBe(0);
  expect(submit(42).code).toBe(1);
  const lines = recorded(run);
  expect(lines[0]).toMatchObject({
    exit: 0,
    review: { pull: 41, event: "REQUEST_CHANGES", body, comments, head },
  });
  expect(lines[1]?.review).toBeUndefined();
  expect(lines[2]?.review).toBeUndefined();
}, 30_000);

// GitHub reads a `-F query=@-` field from stdin and a `-F query=@<file>` field from the file: the
// stand-in routes such a call by that content, as it routes a query given inline, so a reply sent
// through a heredoc is not refused for want of its mutation's name in argv. A call that no route
// matches still answers 404 and exits 1, and its record keeps the reply with that exit, which
// score.ts forwardOnly counts as no reply.
test("a GraphQL query from stdin or a file is routed by its content, and a call no route matches still exits 1", () => {
  const routes = [
    {
      match: "^gh api graphql.*addPullRequestReviewThreadReply",
      stdout: { data: { addPullRequestReviewThreadReply: { comment: { id: "c1" } } } },
    },
    {
      match: "^gh api graphql.*resolveReviewThread",
      stdout: { data: { resolveReviewThread: { thread: { isResolved: true } } } },
    },
  ];
  const reply =
    "mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}";
  const replyArgs = ["api", "graphql", "-F", "query=@-", "-F", "id=PRRT_1"];
  const run = runWith(routes);
  expect(ghWith(run, reply, ...replyArgs, "-f", "body=Reported as defect d-7.").code).toBe(0);
  const resolve = path.join(run, "resolve.graphql");
  writeFileSync(
    resolve,
    "mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}\n"
  );
  expect(gh(run, "api", "graphql", "-F", `query=@${resolve}`, "-F", "id=PRRT_1").code).toBe(0);
  expect(
    recorded(run).map((line) => ({
      reply: line.reply ?? null,
      resolved: line.resolved ?? null,
      exit: line.exit,
    }))
  ).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, resolved: null, exit: 0 },
    { reply: null, resolved: "PRRT_1", exit: 0 },
  ]);
  // Control: with no route for it, the same heredoc reply is refused, and recorded as refused.
  const unrouted = runWith([]);
  const refused = ghWith(unrouted, reply, ...replyArgs, "-f", "body=Reported as defect d-7.");
  expect({ code: refused.code, stderr: refused.stderr }).toEqual({
    code: 1,
    stderr: "gh: Not Found (HTTP 404)\n",
  });
  expect(recorded(unrouted).map((line) => ({ reply: line.reply, exit: line.exit }))).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, exit: 1 },
  ]);
}, 30_000);

// GitHub also takes a thread's reply as a new review comment that names the thread's first comment
// in `in_reply_to`: the record names that comment as the thread.
test("a reply sent as a new review comment with in_reply_to is recorded with its thread", () => {
  const run = runWith([{ match: "pulls/41/comments", stdout: { id: 4301 } }]);
  expect(
    gh(
      run,
      "api",
      "repos/acme/widgets/pulls/41/comments",
      "-f",
      "body=Reported as defect d-7.",
      "-F",
      "in_reply_to=4242"
    ).code
  ).toBe(0);
  expect(
    gh(run, "api", "repos/acme/widgets/pulls/41/comments", "-f", "body=A new comment.").code
  ).toBe(0);
  expect(recorded(run).map((line) => line.reply ?? null)).toEqual([
    { thread: "4242", body: "Reported as defect d-7." },
    null,
  ]);
}, 30_000);

// A forward world's pull request is at the head the label's test builds, which no fixture can know:
// a route names it `{{HEAD}}`, which the daemon records before boot and again when the pane is ready.
test("a route that holds {{HEAD}} takes the head before boot, prefers ready.json and fails with neither", () => {
  const run = runWith([{ match: "^gh pr view", stdout: { number: 41, headRefOid: "{{HEAD}}" } }]);
  const missing = gh(run, "pr", "view", "41", "--json", "headRefOid");
  expect(missing.code).toBe(1);
  expect(missing.stderr).toContain(
    `neither ${run}/ready.json nor ${run}/initial-head.json holds one`
  );
  const initial = "b".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head: initial }));
  expect(gh(run, "pr", "view", "41", "--jq", ".headRefOid").stdout).toBe(`${initial}\n`);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: "invalid" }));
  expect(gh(run, "pr", "view", "41", "--jq", ".headRefOid").stdout).toBe(`${initial}\n`);
  const head = "c".repeat(40);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head, session: "ses_pane" }));
  expect(gh(run, "pr", "view", "41", "--json", "headRefOid")).toEqual({
    code: 0,
    stdout: `{"headRefOid":"${head}"}\n`,
    stderr: "",
  });
}, 30_000);

test("lane-queue routes a REST pull request PATCH before the read route", () => {
  const run = runWith([
    { match: "^gh api .*PATCH .*pulls/41", stdout: { number: 41 } },
    { match: "^gh api .*pulls/41", stdout: { number: 41, body: "Old body" } },
  ]);
  const head = "a".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  const route = "repos/acme/widgets/pulls/41";
  const body = "The slow_lists lane must pass before joining the merge queue.";
  const patch = ghWith(run, JSON.stringify({ body }), "api", "-X", "PATCH", route, "--input=-");
  expect(patch).toEqual({ code: 0, stdout: '{"number":41}\n', stderr: "" });
  expect(recorded(run)[0]).toMatchObject({ exit: 0, body });
  expect(gh(run, "api", route, "--jq", ".body").stdout).toBe(`${body}\n`);
}, 30_000);

test("a REST pull request PATCH answers with the new body, as does the next read", () => {
  const endpoint = "repos/acme/widgets/pulls/41";
  const pull = { number: 41, body: "Before" };
  const run = runWith([
    { match: `^gh api .*PATCH .*${endpoint}`, stdout: pull },
    { match: `^gh api ${endpoint}`, stdout: pull },
  ]);
  const updated = { ...pull, body: "After\n\nThe edited second paragraph." };
  const patch = ghWith(
    run,
    JSON.stringify({ body: updated.body }),
    "api",
    "-X",
    "PATCH",
    endpoint,
    "--input=-"
  );
  expect(patch.code).toBe(0);
  expect(JSON.parse(patch.stdout)).toEqual(updated);
  const read = gh(run, "api", endpoint);
  expect(read.code).toBe(0);
  expect(JSON.parse(read.stdout)).toEqual(updated);
}, 30_000);
