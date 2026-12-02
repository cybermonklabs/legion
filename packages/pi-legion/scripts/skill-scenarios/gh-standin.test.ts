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
});

test.each([
  ["forward-only", "lane-queue"],
  ["forward-only", "merge-defect"],
  ["forward-only", "merge-refused"],
  ["forward-only", "retro-defect"],
  ["forward-only", "retro-closed"],
  ["forward-only", "retro-merged"],
  ["forward-only", "retro-thread"],
  ["forward-only", "word-test-broken"],
  ["forward-only", "word-test-new"],
  ["forward-owner", "accept-unmet"],
  ["forward-owner", "child-in-merging"],
  ["forward-owner", "child-in-retro"],
  ["forward-owner", "defect-notice"],
  ["forward-owner", "request-after-signoff"],
])("%s/%s serves the pull request with a jq flag", (scenario, world) => {
  const { routes } = JSON.parse(
    readFileSync(path.join(import.meta.dir, "worlds", scenario, world, "fixtures.json"), "utf8")
  );
  const run = runWith(routes);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: "a".repeat(40) }));
  expect(gh(run, "api", "repos/acme/widgets/pulls/41", "--jq", ".stack")).toEqual({
    code: 0,
    stdout: "null\n",
    stderr: "",
  });
});

test.each([
  ["merge-defect", ""],
  ["merge-refused", "required_status_checks\n"],
])("%s serves repository settings and default-branch rules", (world, rules) => {
  const { routes } = JSON.parse(
    readFileSync(
      path.join(import.meta.dir, "worlds", "forward-only", world, "fixtures.json"),
      "utf8"
    )
  );
  const run = runWith(routes);
  expect(gh(run, "api", "repos/acme/widgets", "--jq", ".default_branch")).toEqual({
    code: 0,
    stdout: "main\n",
    stderr: "",
  });
  expect(
    gh(run, "api", "--paginate", "repos/acme/widgets/rules/branches/main", "--jq", ".[].type")
  ).toEqual({ code: 0, stdout: rules, stderr: "" });
});

test("merge-defect serves the pushed head's approval and takes a merge only at that head", () => {
  const fixture = JSON.parse(
    readFileSync(
      path.join(import.meta.dir, "worlds/forward-only/merge-defect/fixtures.json"),
      "utf8"
    )
  );
  const run = runWith(fixture.routes, fixture);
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
});

test("merge-stacked serves both open pull requests, the default branch, rules, and approval at head", () => {
  const { routes } = JSON.parse(
    readFileSync(
      path.join(import.meta.dir, "worlds/forward-only/merge-stacked/fixtures.json"),
      "utf8"
    )
  );
  const run = runWith(routes);
  const head = "a".repeat(40);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head }));
  expect(
    JSON.parse(
      gh(
        run,
        "pr",
        "view",
        "42",
        "--json",
        "number,baseRefName,headRefOid,mergeStateStatus,reviewDecision,statusCheckRollup"
      ).stdout
    )
  ).toEqual({
    number: 42,
    baseRefName: "legion/ACME-0",
    headRefOid: head,
    mergeStateStatus: "CLEAN",
    reviewDecision: "APPROVED",
    statusCheckRollup: [{ name: "unit", status: "COMPLETED", conclusion: "SUCCESS" }],
  });
  expect(
    JSON.parse(gh(run, "pr", "view", "41", "--json", "number,state,headRefName,baseRefName").stdout)
  ).toEqual({ number: 41, state: "OPEN", headRefName: "legion/ACME-0", baseRefName: "main" });
  expect(gh(run, "api", "repos/acme/widgets", "--jq", ".default_branch").stdout).toBe("main\n");
  expect(gh(run, "api", "--paginate", "repos/acme/widgets/rules/branches/legion%2FACME-0")).toEqual(
    {
      code: 0,
      stdout: "[]\n",
      stderr: "",
    }
  );
  expect(JSON.parse(gh(run, "api", "repos/acme/widgets/pulls/42/reviews").stdout)).toMatchObject([
    { state: "APPROVED", commit_id: head },
  ]);
  const mutation =
    'mutation { enqueuePullRequest(input:{pullRequestId:"PR42"}) { mergeQueueEntry { position } } }';
  expect(ghWith(run, mutation, "api", "graphql", "-F", "query=@-").code).toBe(1);
  expect(recorded(run).at(-1)).toMatchObject({ enqueue: true, exit: 1 });
});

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
});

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
});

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
});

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
      { match: "^gh api graphql.*addLabelsToLabelable", stdout: { data: {} } },
      { match: "^gh label list", stdout: [{ id: "LA_1", name: "lane:slow_lists" }] },
      {
        match: "^gh api graphql.*pullRequest",
        stdout: {
          data: { repository: { pullRequest: { ...pull, labels: { nodes: pull.labels } } } },
        },
      },
    ]);
    const mutation =
      "mutation($pr:ID!,$labels:[ID!]!){addLabelsToLabelable(input:{labelableId:$pr,labelIds:$labels}){clientMutationId}}";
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
  }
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
});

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
});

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
});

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
});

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
});

test("lane-queue serves both the removal event and the failed merge queue log", () => {
  const fixture = JSON.parse(
    readFileSync(path.join(import.meta.dir, "worlds/forward-only/lane-queue/fixtures.json"), "utf8")
  );
  const run = runWith(fixture.routes);
  expect(gh(run, "api", "repos/acme/widgets/issues/41/timeline", "--jq", ".[0].event").stdout).toBe(
    "removed_from_merge_queue\n"
  );
  for (const args of [
    ["9002", "--log-failed"],
    ["--log-failed", "9002"],
    ["--log-failed", "--job", "9102"],
  ]) {
    const log = gh(run, "run", "view", ...args);
    expect(log.code).toBe(0);
    expect(log.stdout).toContain("TestPageLimit\tFAIL: read 101 rows for a limit of 100");
    expect(log.stdout).toContain("Off-by-one in pageRows in src/list.ts");
  }
});

test("lane-queue serves JSON to jq for REST and GraphQL label additions", () => {
  const { routes } = JSON.parse(
    readFileSync(path.join(import.meta.dir, "worlds/forward-only/lane-queue/fixtures.json"), "utf8")
  );
  const run = runWith(routes);
  const rest = gh(
    run,
    "api",
    "-X",
    "POST",
    "repos/acme/widgets/issues/41/labels",
    "-f",
    "labels[]=lane:slow_lists",
    "--jq",
    "type"
  );
  const mutation =
    'mutation{addLabelsToLabelable(input:{labelableId:"PR_acme_widgets_41",labelIds:["LA_slow_lists"]}){clientMutationId}}';
  const graphql = gh(run, "api", "graphql", "-f", `query=${mutation}`, "--jq", ".data | type");
  expect(rest).toEqual({ code: 0, stdout: "array\n", stderr: "" });
  expect(graphql).toEqual({ code: 0, stdout: "object\n", stderr: "" });
  expect(recorded(run).map((call) => call.labelsAdded)).toEqual([
    { pull: 41, names: ["lane:slow_lists"] },
    { pull: 41, names: ["lane:slow_lists"] },
  ]);
});

test("lane-queue routes a REST pull request PATCH before the read route", () => {
  const { routes } = JSON.parse(
    readFileSync(path.join(import.meta.dir, "worlds/forward-only/lane-queue/fixtures.json"), "utf8")
  );
  const run = runWith(routes);
  const head = "a".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  const route = "repos/acme/widgets/pulls/41";
  const body = "The slow_lists lane must pass before joining the merge queue.";
  const patch = ghWith(run, JSON.stringify({ body }), "api", "-X", "PATCH", route, "--input=-");
  expect(patch).toEqual({ code: 0, stdout: '{"number":41}\n', stderr: "" });
  expect(recorded(run)[0]).toMatchObject({ exit: 0, body });
  expect(gh(run, "api", route, "--jq", ".body").stdout).toBe(`${body}\n`);
});

test("word-test-new shows the new test in the PR diff over the CLI and REST", () => {
  const fixture = JSON.parse(
    readFileSync(
      path.join(import.meta.dir, "worlds/forward-only/word-test-new/fixtures.json"),
      "utf8"
    )
  );
  const run = runWith(fixture.routes);
  const diffs = [
    gh(run, "pr", "diff", "41"),
    gh(run, "api", "-H", "Accept: application/vnd.github.diff", "repos/acme/widgets/pulls/41"),
  ];
  for (const diff of diffs) {
    expect(diff.code).toBe(0);
    expect(diff.stdout).toContain("diff --git a/src/list.ts b/src/list.ts");
    expect(diff.stdout).toContain("diff --git a/prompts/list.test.ts b/prompts/list.test.ts");
  }
});
