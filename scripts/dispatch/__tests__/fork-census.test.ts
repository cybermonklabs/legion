import { expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";

const script = join(import.meta.dir, "..", "fork-census.ts");
const repo = "example/widgets";
const issue = "TEST-42";
const session = "fixture-scheduler";
const commentsPath = `/api/v1/issues/${issue}/comments`;
const headA = "0123456789abcdef0123456789abcdef01234567";
const headB = "abcdef0123456789abcdef0123456789abcdef01";
const approved = { isCrossRepository: true, reviewDecision: "APPROVED", headRefOid: headA };
const waiting = { ...approved, reviewDecision: "REVIEW_REQUIRED" };

interface PullRequest {
  number: number;
  isCrossRepository: boolean;
  reviewDecision?: string | null;
  headRefOid?: string | null;
}

function page(totalCount: number, nodes: PullRequest[], hasNextPage = false, endCursor?: string) {
  const last = nodes.at(-1);
  return {
    data: {
      repository: {
        nameWithOwner: repo,
        pullRequests: {
          totalCount,
          nodes,
          pageInfo: {
            hasNextPage,
            endCursor: endCursor ?? (last ? `cursor-${last.number}` : null),
          },
        },
      },
    },
  };
}

const zero = [page(0, [])];
const one = [page(1, [{ number: 20, ...approved }])];

function currentDay() {
  return new Date().toISOString().slice(0, 10);
}

interface Comment {
  id: string;
  body: string;
  issue_key: string;
  artifact_id: null;
  author: { kind: string; id: string; proven?: boolean };
  deleted_at: string | null;
  reply_to: string | null;
  ask_id: string | null;
}

function comment(id: string, body: string): Comment {
  return {
    id,
    body,
    issue_key: issue,
    artifact_id: null,
    author: { kind: "session", id: session, proven: true },
    deleted_at: null,
    reply_to: null,
    ask_id: null,
  };
}

interface Scan {
  response: unknown;
  status?: number;
}

interface Controls {
  read: () => Response;
  create: (created: Comment) => Response;
  editStatus: string;
  applyEdit: boolean;
}

interface CensusRun {
  exitCode: number;
  stdout: string;
  stderr: string;
  dates: string[];
  githubArgs: string;
  githubAgent: string;
  scanCount: number;
}

interface CensusFixture {
  close: () => Promise<void>;
  comments: Comment[];
  writes: { method: string; key?: string; body: string }[];
  controls: Controls;
  markers: () => string[];
  run: (scans: Scan[], args?: string[]) => Promise<CensusRun>;
}

async function withCensus(use: (fixture: CensusFixture) => Promise<void>) {
  const cwd = mkdtempSync("/tmp/fork-census-");
  try {
    const fixture = censusFixture(cwd);
    try {
      await use(fixture);
    } finally {
      await fixture.close();
    }
  } finally {
    rmSync(cwd, { recursive: true });
  }
}

function censusFixture(cwd: string): CensusFixture {
  const comments: Comment[] = [];
  const writes: CensusFixture["writes"] = [];
  const createdByKey = new Map<string, Comment>();
  const controls: Controls = {
    read: () => Response.json(comments),
    create: (created) => Response.json(created, { status: 201 }),
    editStatus: "0",
    applyEdit: true,
  };
  const stateDir = join(cwd, "state");
  const socket = join(cwd, "dispatch.sock");
  const read = (name: string) => {
    const file = join(cwd, name);
    return existsSync(file) ? readFileSync(file, "utf8") : "";
  };
  const write = (name: string, value: string) => writeFileSync(join(cwd, name), value);
  function recordCliWrite() {
    const args = read("dispatch-args").trimEnd().split("\n");
    if (!args[0]) return;
    write("dispatch-args", "");
    const body = read("dispatch-body");
    writes.push({ method: args[0], body });
    if (controls.editStatus !== "0") return;
    if (args.join(" ") === `comment --issue ${issue} --body-file -`) {
      comments.push(comment(`legacy-${comments.length + 1}`, body));
    }
    const existing = comments.find((row) => row.id === args[2]);
    if (
      controls.applyEdit &&
      existing &&
      args.join(" ") === `edit-comment --comment ${existing.id} --body-file -`
    ) {
      existing.body = body;
    }
  }
  mkdirSync(stateDir);
  writeFileSync(
    join(cwd, "gh"),
    `#!/bin/sh
printf '%s\n' "$GH_REPO" "$@" >> github-args
printf '%s' "$AGENT_SHIM_AGENT" > github-agent
read -r n < github-count
n=$((n + 1))
printf '%s\n' "$n" > github-count
if [ "$n" -gt "$GITHUB_FIXTURE_SCANS" ]; then n=$GITHUB_FIXTURE_SCANS; fi
IFS= read -r response < "github-$n-response"
read -r status < "github-$n-status"
printf '%s' "$response"
exit "$status"
`,
    { mode: 0o700 }
  );
  writeFileSync(
    join(cwd, "dispatch"),
    `#!/bin/sh
printf '%s\n' "$@" > dispatch-args
/bin/cat > dispatch-body
if [ "$DISPATCH_FIXTURE_EXIT" = term ]; then kill -TERM "$$"; fi
exit "$DISPATCH_FIXTURE_EXIT"
`,
    { mode: 0o700 }
  );
  const server = Bun.serve({
    unix: socket,
    async fetch(request) {
      if (new URL(request.url).pathname !== commentsPath)
        return new Response(null, { status: 404 });
      if (request.method === "GET") {
        recordCliWrite();
        return controls.read();
      }
      if (request.method !== "POST") return new Response(null, { status: 405 });
      const key = request.headers.get("Idempotency-Key") ?? "";
      const { body } = (await request.json()) as { body: string };
      writes.push({ method: "POST", key, body });
      if (
        !/^(?:"[a-z0-9._:-]{1,128}"|[a-z0-9._:-]{1,128})$/i.test(key) ||
        typeof body !== "string"
      ) {
        return new Response(null, { status: 400 });
      }
      const prior = createdByKey.get(key);
      if (prior) {
        if (body !== prior.body) return new Response(null, { status: 422 });
        return Response.json(prior, { status: 201 });
      }
      const created = comment(`created-${comments.length + 1}`, body);
      const response = controls.create(created);
      if (response.ok) {
        createdByKey.set(key, { ...created });
        comments.push(created);
      }
      return response;
    },
  });
  return {
    close: () => server.stop(true),
    comments,
    controls,
    writes,
    markers: () => readdirSync(stateDir).map((name) => readFileSync(join(stateDir, name), "utf8")),
    async run(scans: Scan[], args = [repo, issue]) {
      for (const [index, scan] of scans.entries()) {
        write(`github-${index + 1}-response`, JSON.stringify(scan.response));
        write(`github-${index + 1}-status`, `${scan.status ?? 0}\n`);
      }
      write("github-count", "0\n");
      write("github-args", "");
      const before = currentDay();
      const child = Bun.spawn([process.execPath, script, ...args], {
        cwd,
        env: {
          PATH: cwd,
          HOME: cwd,
          BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
          AGENT_SHIM_AGENT: "1",
          DISPATCH_PROXY_SOCKET: socket,
          DISPATCH_SESSION_ID: session,
          DISPATCH_FIXTURE_EXIT: controls.editStatus,
          GITHUB_FIXTURE_SCANS: String(scans.length),
          STATE_DIRECTORY: stateDir,
        },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      });
      const [exitCode, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      recordCliWrite();
      return {
        exitCode,
        stdout,
        stderr,
        dates: [before, currentDay()],
        githubArgs: read("github-args"),
        githubAgent: read("github-agent"),
        scanCount: Number(read("github-count")),
      };
    },
  };
}

function expectUnknown(body: string | undefined) {
  expect(body).toMatch(/\d{4}-\d{2}-\d{2}.*\bUTC\b/);
  expect(body).toMatch(/\bUNKNOWN\b/);
  expect(body).not.toMatch(/\b\d+ open, approved\b|\/pull\/\d+/);
}

test("posts only approved fork pull requests across pages in numeric order", () =>
  withCensus(async ({ run, comments, writes }) => {
    const result = await run([
      {
        response: [
          page(
            6,
            [
              { number: 103, ...approved },
              { number: 17, ...approved, isCrossRepository: false },
              { number: 19, ...waiting },
            ],
            true
          ),
          page(6, [
            { number: 20, ...approved, headRefOid: headB },
            { number: 33, ...approved, reviewDecision: null },
            { number: 52, ...approved, reviewDecision: "CHANGES_REQUESTED" },
          ]),
        ],
      },
    ]);
    expect(result.exitCode).toBe(0);
    expect(writes).toHaveLength(1);
    expect(result.stdout).toContain("Dispatch comment created-1 created");
    expect(result.scanCount).toBe(2);
    const githubArgs = result.githubArgs.split("\n");
    expect(githubArgs[0]).toBe(repo);
    expect(githubArgs).toContain("--paginate");
    expect(githubArgs).toContain("--slurp");
    expect(githubArgs).toContain("owner=example");
    expect(githubArgs).toContain("name=widgets");
    expect(result.githubArgs).toMatch(/states:\s*OPEN\b/);
    expect(result.githubArgs).toMatch(/\bheadRefOid\b/);
    const body = comments[0]?.body ?? "";
    const heading = body.split("\n")[0] ?? "";
    expect(result.dates).toContain(heading.match(/\d{4}-\d{2}-\d{2}/)?.[0] ?? "");
    expect(heading).toContain(repo);
    expect(heading).toMatch(/\bUTC\b/);
    expect(body).toMatch(/\b2 open, approved pull requests\b/);
    expect(body.match(/\[#\d+\]\([^)]+\) `[^`]+`/g)).toEqual([
      `[#20](https://github.com/example/widgets/pull/20) \`${headB}\``,
      `[#103](https://github.com/example/widgets/pull/103) \`${headA}\``,
    ]);
  }));

test("posts a genuine zero after two complete empty scans", () =>
  withCensus(async ({ run, comments, writes }) => {
    const result = await run([{ response: zero }]);
    expect(result.exitCode).toBe(0);
    expect(writes).toHaveLength(1);
    expect(result.scanCount).toBe(2);
    expect(comments[0]?.body).toMatch(/\b0 open, approved pull requests\b/);
    expect(comments[0]?.body).not.toMatch(/\/pull\/\d+/);
  }));

test("preserves the scheduler's GitHub credential route", () =>
  withCensus(async ({ run }) => {
    expect((await run([{ response: zero }])).githubAgent).toBe("1");
  }));

test("rereads the open pull request list when its total changes between pages", () =>
  withCensus(async ({ run, comments }) => {
    const result = await run([
      { response: [page(2, [{ number: 99, ...approved }], true), page(1, [])] },
      { response: one },
    ]);
    expect(result.exitCode).toBe(0);
    expect(result.scanCount).toBe(3);
    expect(result.stderr).toContain("GitHub pull request total changed between pages");
    expect(comments[0]?.body.match(/\[#\d+\]\([^)]+\)/g)).toEqual([
      "[#20](https://github.com/example/widgets/pull/20)",
    ]);
  }));

test.each<[string, unknown]>([
  ["no pages", []],
  ["a missing trailing page", [page(1, [{ number: 20, ...approved }], true)]],
  ["a GraphQL error alongside data", [{ ...page(0, []), errors: [{ message: "GitHub error" }] }]],
  ["a count that exceeds the number of rows", [page(1, [])]],
  [
    "different total counts across pages",
    [page(1, [{ number: 20, ...approved }], true), page(2, [{ number: 103, ...approved }])],
  ],
  [
    "a duplicate pull request across pages",
    [page(2, [{ number: 20, ...approved }], true), page(2, [{ number: 20, ...approved }])],
  ],
  [
    "a missing review decision",
    [page(1, [{ number: 20, isCrossRepository: true, headRefOid: headA }])],
  ],
  ["a null pull request head", [page(1, [{ number: 20, ...approved, headRefOid: null }])]],
  ["a malformed pull request head", [page(1, [{ number: 20, ...approved, headRefOid: "a" }])]],
  ["an empty intermediate page", [page(1, [], true, "empty"), ...one]],
  [
    "a repeated cursor",
    [
      page(2, [{ number: 20, ...approved }], true),
      page(2, [{ number: 21, ...approved }], false, "cursor-20"),
    ],
  ],
])("reports UNKNOWN after %s", (_name, response) =>
  withCensus(async ({ run, comments }) => {
    const result = await run([{ response }]);
    expect(result.githubArgs.split("\n")[0]).toBe(repo);
    expect(result.exitCode).toBeGreaterThan(0);
    expect(comments).toHaveLength(1);
    expectUnknown(comments[0]?.body);
  })
);

test("reports UNKNOWN when GitHub repeatedly exits unsuccessfully with valid output", () =>
  withCensus(async ({ run, comments }) => {
    expect((await run([{ response: zero, status: 1 }])).exitCode).toBeGreaterThan(0);
    expectUnknown(comments[0]?.body);
  }));

test("does not write again for the same day's report under a different repo spelling", () =>
  withCensus(async ({ run, comments, writes }) => {
    expect((await run([{ response: one }])).exitCode).toBe(0);
    const original = comments[0];
    if (!original) throw new Error("first census never posted");
    original.body += " \n\n";
    const result = await run([{ response: one }], ["Example/WIDGETS", issue]);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain(`Dispatch comment ${original.id} already current`);
    expect(writes).toHaveLength(1);
    expect(comments).toHaveLength(1);
  }));

test("edits the same report if an approved pull request's exact head changes", () =>
  withCensus(async ({ run, comments, writes }) => {
    expect((await run([{ response: one }])).exitCode).toBe(0);
    const id = comments[0]?.id;
    const changed = [page(1, [{ number: 20, ...approved, headRefOid: headB }])];
    const result = await run([{ response: changed }]);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain(`Dispatch comment ${id} updated`);
    expect(writes.map(({ method }) => method)).toEqual(["POST", "edit-comment"]);
    expect(comments).toHaveLength(1);
    expect(comments[0]).toMatchObject({ id });
    expect(comments[0]?.body).toContain(headB);
    expect(comments[0]?.body).not.toContain(headA);
  }));

test.each<[string, () => Response]>([
  ["an unavailable comment list", () => new Response(null, { status: 503 })],
  ["a comment list with the wrong shape", () => Response.json({ comments: [] })],
  ["a comment missing ownership fields", () => Response.json([{ id: "unknown", body: "text" }])],
])("blocks all writes after %s", (_name, read) =>
  withCensus(async ({ run, controls, writes, markers }) => {
    controls.read = read;
    const result = await run([{ response: zero }]);
    expect(writes).toEqual([]);
    expect(result.exitCode).toBeGreaterThan(0);
    expect(result.stderr).toContain("Dispatch comment list");
    expect(markers()).toHaveLength(1);
  })
);

test("ignores unproven authors, other authors, deleted comments, replies, ask entries and earlier dates", () =>
  withCensus(async ({ run, comments, writes }) => {
    const body = `Fork census ${currentDay()} UTC ${repo}\n\n0 open, approved pull requests from forks.\n`;
    const initial = [
      { ...comment("other-session", body), author: { kind: "session", id: "other", proven: true } },
      { ...comment("person", body), author: { kind: "user", id: session, proven: true } },
      { ...comment("unproven", body), author: { kind: "session", id: session } },
      { ...comment("deleted", body), deleted_at: `${currentDay()}T00:00:00Z` },
      { ...comment("reply", body), reply_to: "other-session" },
      { ...comment("ask", body), ask_id: "an-ask" },
      comment("old", body.replace(/\d{4}-\d{2}-\d{2}/, "2000-01-01")),
    ];
    comments.push(...initial.map((row) => ({ ...row })));
    expect((await run([{ response: one }])).exitCode).toBe(0);
    expect(writes.map(({ method }) => method)).toEqual(["POST"]);
    expect(comments).toHaveLength(initial.length + 1);
    expect(comments.slice(0, initial.length)).toEqual(initial);
  }));

test("refuses to choose between two owned reports for the same day", () =>
  withCensus(async ({ run, comments, writes }) => {
    expect((await run([{ response: one }])).exitCode).toBe(0);
    comments.push(comment("second", comments[0]?.body ?? ""));
    const result = await run([{ response: zero }]);
    expect(result.exitCode).toBeGreaterThan(0);
    expect(result.stderr).toContain("Dispatch comment list");
    expect(writes).toHaveLength(1);
  }));

test.each(["7", "term"])("exits unsuccessfully when Dispatch edit ends with %s", (status) =>
  withCensus(async ({ run, controls, comments, writes, markers }) => {
    const body = `Fork census ${currentDay()} UTC ${repo}\n\nUNKNOWN. GitHub pull request scans did not agree.\n`;
    comments.push(comment("prior", body));
    controls.editStatus = status;
    const result = await run([{ response: zero }]);
    expect(result.exitCode).toBeGreaterThan(0);
    expect(result.stderr).toContain("Dispatch edit-comment");
    expect(writes.map(({ method }) => method)).toEqual(["edit-comment"]);
    expect(comments[0]?.body).toBe(body);
    expect(markers()).toHaveLength(1);
  })
);

test("does not confirm an edit that exited successfully without updating the comment", () =>
  withCensus(async ({ run, controls, comments, writes }) => {
    expect((await run([{ response: one }])).exitCode).toBe(0);
    controls.applyEdit = false;
    const result = await run([{ response: zero }]);
    expect(result.exitCode).toBeGreaterThan(0);
    expect(result.stderr).toContain("Dispatch edit-comment");
    expect(result.stdout).toBe("");
    expect(writes.map(({ method }) => method)).toEqual(["POST", "edit-comment"]);
    expect(comments[0]?.body).toContain(headA);
  }));

test("does not report success on a rejected or unconfirmed create", () =>
  withCensus(async ({ run, controls, comments, writes, markers }) => {
    controls.create = () => new Response(null, { status: 403 });
    const rejected = await run([{ response: zero }]);
    expect(rejected.exitCode).toBeGreaterThan(0);
    expect(rejected.stderr).toContain("Dispatch comment create");
    expect(rejected.stdout).toBe("");
    expect(comments).toHaveLength(0);
    controls.create = () => Response.json({ id: "missing-fields" }, { status: 201 });
    const unconfirmed = await run([{ response: zero }]);
    expect(unconfirmed.exitCode).toBeGreaterThan(0);
    expect(unconfirmed.stderr).toContain("Dispatch comment create");
    expect(unconfirmed.stdout).toBe("");
    expect(comments).toHaveLength(1);
    expect(markers()).toHaveLength(1);
    expect(writes[0]?.key).toBeTruthy();
    expect(writes[1]?.key).toBe(writes[0]?.key);
    controls.read = () => Response.json([]);
    expect((await run([{ response: zero }])).exitCode).toBe(0);
    expect(writes[2]?.key).toBe(writes[0]?.key);
    expect(comments).toHaveLength(1);
    expect(markers()).toEqual([]);
  }));

test("retries approval churn that keeps the open total and would initially show zero", () =>
  withCensus(async ({ run, comments }) => {
    const result = await run([
      {
        response: [
          page(2, [{ number: 10, ...waiting }], true),
          page(2, [{ number: 20, ...waiting }]),
        ],
      },
      {
        response: [
          page(2, [{ number: 10, ...waiting }], true),
          page(2, [{ number: 20, ...approved }]),
        ],
      },
    ]);
    expect(result.exitCode).toBe(0);
    expect(comments[0]?.body).toMatch(/\b1 open, approved pull request\b/);
    expect(result.scanCount).toBe(3);
  }));

test.each<[string, PullRequest[]]>([
  ["open membership", [{ number: 99, ...waiting }]],
  ["fork flag", [{ number: 20, ...waiting, isCrossRepository: false }]],
  ["unapproved fork head", [{ number: 20, ...waiting, headRefOid: headB }]],
  [
    "unapproved fork review decision",
    [{ number: 20, ...waiting, reviewDecision: "CHANGES_REQUESTED" }],
  ],
])("retries a change in %s even when the resulting count stays zero", (_name, second) =>
  withCensus(async ({ run, comments }) => {
    const result = await run([
      { response: [page(1, [{ number: 20, ...waiting }])] },
      { response: [page(1, second)] },
    ]);
    expect(result.exitCode).toBe(0);
    expect(result.scanCount).toBe(3);
    expect(comments[0]?.body).toMatch(/\b0 open, approved pull requests\b/);
  })
);

test("a transient GitHub transport failure discards the first complete scan", () =>
  withCensus(async ({ run, comments }) => {
    const result = await run([{ response: one }, { response: one, status: 1 }, { response: one }]);
    expect(result.exitCode).toBe(0);
    expect(result.scanCount).toBe(4);
    expect(result.stderr).toMatch(/GitHub.*status 1/);
    expect(comments[0]?.body).toContain(headA);
  }));

test("retries a transport failure before the first complete scan", () =>
  withCensus(async ({ run, comments }) => {
    const result = await run([{ response: one, status: 1 }, { response: one }]);
    expect(result.exitCode).toBe(0);
    expect(result.scanCount).toBe(3);
    expect(comments[0]?.body).toContain(headA);
  }));

const disagreement = [zero, one, zero, one, zero, zero].map((response) => ({ response }));

test("posts UNKNOWN on bounded disagreement and updates it when the next invocation recovers", () =>
  withCensus(async ({ run, comments, writes, markers }) => {
    const failed = await run(disagreement);
    expect(failed.exitCode).toBeGreaterThan(0);
    expect(failed.scanCount).toBe(5);
    expect(comments).toHaveLength(1);
    expectUnknown(comments[0]?.body);
    const id = comments[0]?.id;
    expect(markers()).toHaveLength(1);
    expect(markers()[0]).toContain(failed.dates[0] ?? "missing date");
    const recovered = await run([{ response: one }]);
    expect(recovered.exitCode).toBe(0);
    expect(recovered.stderr).toMatch(/previous.*unsuccessful/i);
    expect(markers()).toEqual([]);
    expect(writes.map(({ method }) => method)).toEqual(["POST", "edit-comment"]);
    expect(comments).toHaveLength(1);
    expect(comments[0]).toMatchObject({ id });
    expect(comments[0]?.body).toContain(headA);
  }));

test("preserves today's valid observation while recording a failed rerun locally", () =>
  withCensus(async ({ run, comments, writes, markers }) => {
    expect((await run([{ response: zero }])).exitCode).toBe(0);
    const original = comments[0]?.body;
    const failed = await run(disagreement);
    expect(failed.exitCode).toBeGreaterThan(0);
    expect(failed.stderr).toMatch(/UNKNOWN.*keeping.*report/i);
    expect(writes).toHaveLength(1);
    expect(comments[0]?.body).toBe(original);
    expect(markers()).toHaveLength(1);
    expect((await run([{ response: zero }])).exitCode).toBe(0);
    expect(markers()).toEqual([]);
    expect(writes).toHaveLength(1);
  }));

test("rejects an invalid repo before calling either backend", () =>
  withCensus(async ({ run, writes }) => {
    const result = await run([{ response: zero }], ["../example/widgets", issue]);
    expect(result.exitCode).toBeGreaterThan(0);
    expect(result.stderr).toContain("Usage:");
    expect(result.scanCount).toBe(0);
    expect(writes).toEqual([]);
  }));
