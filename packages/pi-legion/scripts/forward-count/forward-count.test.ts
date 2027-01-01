import { describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import {
  collect,
  headOf,
  type PlantedLine,
  parseSession,
  type Reading,
  reasonOf,
  requestRead,
  transcriptReadOf,
} from "./forward-count";

const SHA1 = "1234567890abcdef1234567890abcdef12345678";
const SHA256 = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789";
const PULL_HEAD = "0fedcba9876543210fedcba9876543210fedcba9";
const AT = "2026-12-29T12:00:00Z";

const WHOLE: [string, string][] = [
  ["SHA-1", SHA1],
  ["SHA-256", SHA256],
];

const NOT_WHOLE: [string, string][] = [
  ["a 41-digit id", `${SHA1}0`],
  ["a SHA-1 id that runs on in upper case", `${SHA1}ABCDEF`],
  ["a 63-digit id", SHA256.slice(1)],
  ["a 65-digit id", `${SHA256}0`],
  ["an 80-digit id", SHA1.repeat(2)],
  ["a 128-digit id", SHA256.repeat(2)],
];

function answersTo(command: string, text: string, isError = false) {
  const session = [
    {
      type: "message",
      timestamp: AT,
      message: {
        role: "assistant",
        content: [{ type: "toolCall", id: "call-1", name: "bash", arguments: { command } }],
      },
    },
    {
      type: "message",
      timestamp: AT,
      message: {
        role: "toolResult",
        toolCallId: "call-1",
        toolName: "bash",
        content: [{ type: "text", text }],
        isError,
      },
    },
  ];
  const { entries } = parseSession(session.map((entry) => JSON.stringify(entry)).join("\n"));
  const { answers } = transcriptReadOf(entries, { apiHosts: ["api.github.com"] });
  return answers.map(({ value, head }) => ({ value, head }));
}

function refusedMerges(id: string) {
  const refusal = "GraphQL: Pull Request is not mergeable (mergePullRequest)";
  return [
    answersTo(`gh pr merge 7 --match-head-commit ${id} --squash`, refusal, true),
    answersTo(`gh pr merge 7 --squash --match-head-commit=${id}`, refusal, true),
  ];
}

function pullRequestReads(id: string) {
  return [
    answersTo(
      "gh pr view 7 --json headRefOid,mergeable,mergeStateStatus",
      JSON.stringify({ headRefOid: id, mergeStateStatus: "DIRTY", mergeable: "CONFLICTING" })
    ),
    answersTo(
      "gh api repos/cybermonklabs/legion/pulls/7",
      JSON.stringify({
        number: 7,
        head: { label: "cybermonklabs:feature", ref: "feature", sha: id },
        base: { label: "cybermonklabs:main", ref: "main", sha: PULL_HEAD },
        mergeable: false,
        mergeable_state: "dirty",
      })
    ),
  ];
}

test.each(WHOLE)("a refused merge is about the whole %s id its flag names", (_format, id) => {
  const blocked = [{ value: "blocked" as const, head: id }];
  expect(refusedMerges(id)).toEqual([blocked, blocked]);
});

test.each(NOT_WHOLE)("a refused merge whose flag names %s is about no commit", (_what, id) => {
  expect(refusedMerges(id)).toEqual([[], []]);
});

test.each(WHOLE)("a pull request's answer is about its whole %s head", (_format, id) => {
  const blocked = [{ value: "blocked" as const, head: id }];
  expect(pullRequestReads(id)).toEqual([blocked, blocked]);
});

test.each(NOT_WHOLE)("a pull request's answer whose head is %s names no head", (_what, id) => {
  const blocked = [{ value: "blocked" as const, head: null }];
  expect(pullRequestReads(id)).toEqual([blocked, blocked]);
});

function reader(answers: Record<string, unknown>) {
  return async <T>(route: string): Promise<T> => {
    if (!(route in answers)) throw new Error(`no answer for ${route}`);
    return answers[route] as T;
  };
}

function headAtReturn(handoffs: Record<string, unknown>, report: string | null = "report-1") {
  return headOf(
    { get: reader(handoffs) },
    {
      rest: reader({
        "/repos/cybermonklabs/legion/pulls/7/commits?per_page=100": [
          { sha: PULL_HEAD, commit: { committer: { date: "2026-12-29T11:00:00Z" } } },
        ],
      }),
      graphql: async () => undefined,
    },
    { report },
    { repo: "cybermonklabs/legion", number: 7 },
    AT
  );
}

function headFromHandoff(body: string) {
  return headAtReturn({ "/api/v2/handoffs/report-1": { body } });
}

test.each([
  ["SHA-256", SHA256, SHA1],
  ["SHA-1", SHA1, SHA256],
])("a handoff's %s head is its top-level one, not a nested one", async (_, head, nested) => {
  const evidence = { head: nested };
  expect(await headFromHandoff(JSON.stringify({ evidence, head }))).toBe(head);
  expect(await headFromHandoff(JSON.stringify({ head, evidence }))).toBe(head);
});

test.each([
  ["is cut short after its head", `{"head":"${SHA1}","note":"cut`],
  ["is an array", JSON.stringify([{ head: SHA1 }])],
  ["is null", "null"],
  ["has only a nested head", JSON.stringify({ evidence: { head: SHA1 } })],
  ["has a head that is no string", JSON.stringify({ head: { head: SHA1 } })],
  ["has an abbreviated head", JSON.stringify({ head: SHA1.slice(0, 12) })],
  ["has an 80-digit head", JSON.stringify({ head: SHA1.repeat(2) })],
])("a handoff that %s leaves the head to the pull request's commits", async (_what, body) => {
  expect(await headFromHandoff(body)).toBe(PULL_HEAD);
});

test("a return with no handoff to read takes the pull request's commits", async () => {
  expect(await headAtReturn({}, null)).toBe(PULL_HEAD);
  expect(await headAtReturn({})).toBe(PULL_HEAD);
});

describe("the posts of an issue longer than one page", () => {
  const person = { kind: "user", id: "alice" };
  const posts = (kind: string) =>
    Array.from({ length: 250 }, (_, index) => ({
      id: `${kind}-${index}`,
      author: { kind: "session", id: "worker" },
      body: "Work goes on.",
      created_at: AT,
    }));
  const asked = { author: person, body: "Please take ACME-1 back.", created_at: AT };
  const comments = [...posts("c"), { id: "c0de", ...asked }];
  const messages = [
    ...posts("d").map((post) => ({ ...post, replies: [] })),
    { ...posts("e")[0], replies: [{ id: "beef", ...asked }] },
    {
      ...posts("f")[0],
      body: "Legion moved this issue from testing back to implementing at the tester's request: R2 fails",
      replies: [],
    },
  ];
  const dispatch = {
    get<T>(route: string): Promise<T> {
      const url = new URL(route, "http://dispatch.example");
      const rows = {
        "/api/v2/issues/ACME-1/comments": comments,
        "/api/v2/issues/ACME-1/messages": messages,
      }[url.pathname];
      if (rows === undefined) return Promise.reject(new Error(`no route ${url.pathname}`));
      return pageOf(rows, url).json() as Promise<T>;
    },
  };

  test.each([
    ["a comment", "comment/c0de"],
    ["a reply to a message", "message/beef"],
  ])("a return that names %s finds the person who asked", async (_, post) => {
    const ref = `dispatch://ACME-1/${post}`;
    expect(await requestRead(dispatch, `as asked in ${ref}`, "ACME-1")).toEqual({
      ref,
      state: "read",
      authorKind: "person",
      at: AT,
      asksForReturn: true,
    });
  });

  test("the daemon's message gives the reason of the return", async () => {
    expect(await reasonOf(dispatch, "ACME-1", { role: "tester" }, AT)).toBe("R2 fails");
  });
});

describe("collect and resolve with local readers", () => {
  const scratch = temporaryDirectories("forward-count");
  const ISSUE = "ACME-9";
  const DEFECT = "health.sh prints warming";
  const REQUIRED = "required-health";
  const day = "2026-11-20";

  function seeded<Parts extends { session: string; ended_at: string }>(parts: Parts) {
    return {
      issue: ISSUE,
      step: 1,
      kind: "merge",
      role: "merger",
      type: "merge",
      agent: "worker",
      attempt: 1,
      started_at: `${day}T09:00:00Z`,
      result: "failed",
      report: "handoff-1",
      ...parts,
    };
  }

  const retro = seeded({
    kind: "retro",
    role: "implementer",
    type: "retro",
    session: "ses-retro",
    ended_at: `${day}T10:10:00Z`,
  });
  const own = seeded({ session: "ses-own", ended_at: `${day}T11:10:00Z` });
  const mixed = seeded({ session: "ses-mixed", ended_at: `${day}T12:10:00Z` });
  const accepted = seeded({
    kind: "step",
    role: "architect",
    type: "acceptance",
    session: "ses-accept",
    result: "passed",
    ended_at: `${day}T13:10:00Z`,
  });
  const lastPass = seeded({
    session: "ses-finished",
    result: "passed",
    ended_at: `${day}T14:10:00Z`,
  });
  const tasks = [
    { task: "retro", steps: [retro] },
    { task: "own", steps: [own] },
    { task: "mixed", steps: [mixed] },
    { task: "finished", steps: [accepted, lastPass] },
  ];
  const moves = [
    { record: retro, from: "retro", reason: `retro defect: ${DEFECT}` },
    { record: own, from: "merging", reason: DEFECT },
    { record: mixed, from: "merging", reason: `${DEFECT}; the CI job ${REQUIRED} failed` },
  ];
  const planted = readFileSync(path.join(import.meta.dir, "planted.jsonl"), "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as PlantedLine);
  const readings: Reading[] = [
    ...(["1", "resolver"] as const).flatMap((reader) =>
      planted.map((line) => ({ return: line.id, reader, model: "made/reader", ...line.true }))
    ),
    {
      return: `${ISSUE}/retro/retro/1`,
      reader: "1",
      model: "made/reader",
      own: true,
      confirmed: {},
    },
    { return: `${ISSUE}/own/merge/1`, reader: "1", model: "made/reader", own: true, confirmed: {} },
    {
      return: `${ISSUE}/mixed/merge/1`,
      reader: "resolver",
      model: "made/reader",
      own: true,
      confirmed: { ci: true },
    },
  ];

  function routes(request: Request): Response | undefined {
    const url = new URL(request.url);
    switch (url.pathname) {
      case "/api/v1/issues":
        if (url.searchParams.get("project") === "BLIND")
          return Response.json({ code: "FORBIDDEN", error: "records refused" }, { status: 403 });
        return Response.json([{ key: ISSUE }]);
      case `/api/v2/issues/${ISSUE}/step-tasks`:
        return pageOf(tasks, url);
      case `/api/v1/issues/${ISSUE}/events`:
        return Response.json([]);
      case `/api/v2/issues/${ISSUE}/messages`:
        return pageOf([], url);
      case `/api/v2/issues/${ISSUE}/comments`:
        return pageOf(
          moves.map(({ record, from, reason }) => ({
            id: record.id,
            created_at: record.ended_at,
            body: `Legion moved this issue from ${from} back to implementing at the ${record.role}'s request: ${reason}`,
          })),
          url
        );
      case `/api/v1/issues/${ISSUE}/coverage`:
        return Response.json({ requirements: [] });
      case `/api/v1/issues/${ISSUE}/results`:
        return Response.json({
          checks: [
            { block_id: "manual-proof", pass_stands: { answer: "yes" } },
            {
              block_id: REQUIRED,
              ci_check: REQUIRED,
              pass_stands: { answer: "no", reason: "fail" },
            },
          ],
        });
      case "/api/v2/handoffs/handoff-1":
        return Response.json({ body: JSON.stringify({ head: SHA1 }) });
    }
    return undefined;
  }

  async function resolveInto(out: string) {
    const file = path.join(out, "readings.jsonl");
    writeFileSync(file, readings.map((row) => `${JSON.stringify(row)}\n`).join(""));
    const script = path.join(import.meta.dir, "forward-count.ts");
    const child = Bun.spawn(
      [process.execPath, script, "resolve", "--out", out, "--readings", file],
      { stdout: "pipe", stderr: "pipe" }
    );
    try {
      return await settled(
        `resolve ${out} exits`,
        Promise.all([child.exited, new Response(child.stderr).text()])
      );
    } finally {
      child.kill("SIGKILL");
    }
  }

  test("task returns, a mixed return's two causes, the last pass and an unread project", async () => {
    const out = scratch();
    const transcripts = path.join(out, "transcripts");
    mkdirSync(transcripts);
    for (const { record } of moves)
      writeFileSync(
        path.join(transcripts, `${record.session}.jsonl`),
        `${JSON.stringify({ type: "session", id: record.session })}\n`
      );
    const unexpected: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const answer = routes(request);
        if (answer !== undefined) return answer;
        unexpected.push(new URL(request.url).pathname);
        return new Response("unexpected route", { status: 404 });
      },
    });
    try {
      await collect({
        dispatchUrl: server.url.origin,
        token: fixtureSecret("dispatch"),
        githubApiUrl: server.url.origin,
        githubToken: fixtureSecret("github"),
        projects: ["ACME", "BLIND"],
        from: day,
        to: day,
        now: new Date("2026-11-21T00:00:00Z"),
        transcripts: { kind: "dir", path: transcripts },
        reasons: "all",
        out,
      });
    } finally {
      await server.stop(true);
    }
    expect(unexpected).toEqual([]);
    const [code, error] = await resolveInto(out);
    expect(code, error).toBe(0);

    const resolved = readFileSync(path.join(out, "resolved.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(
      Object.fromEntries(
        resolved.map((row) => [
          row.task,
          { kind: row.kind, class: row.class, causes: row.causes, final: row.final },
        ])
      )
    ).toEqual({
      retro: {
        kind: "retro",
        class: "against-R23",
        causes: [],
        final: expect.objectContaining({ reader: "1", own: true, confirmed: {} }),
      },
      own: {
        kind: "merge",
        class: "against-R23",
        causes: [],
        final: expect.objectContaining({ reader: "1", own: true, confirmed: {} }),
      },
      mixed: {
        kind: "merge",
        class: "mixed",
        causes: [{ cause: "ci", state: "established", step: null }],
        final: expect.objectContaining({ reader: "resolver", own: true, confirmed: { ci: true } }),
      },
    });

    const summary = (name: string) =>
      readFileSync(path.join(out, `summary-${name}.txt`), "utf8").split("\n");
    expect(summary("ACME")).toEqual(
      expect.arrayContaining([
        "against R23: 2",
        "mixed: 1",
        "pending: 0",
        "unexplained: 0",
        "last steps passed: 1",
        "unknown: none",
        "verdict: fail",
      ])
    );
    expect(summary("BLIND")).toEqual(
      expect.arrayContaining([
        "against R23: 0",
        "last steps passed: 0",
        `unknown: BLIND ${day}`,
        "verdict: unknown",
      ])
    );
    expect(readFileSync(path.join(out, "summary.txt"), "utf8").split("\n")).toEqual(
      expect.arrayContaining(["against R23: 2", "mixed: 1", `unknown: BLIND ${day}`])
    );
  });
});

function taskWithFailedRetro(task: string) {
  return {
    task,
    needs: null,
    document: null,
    steps: [
      {
        id: `retro-of-${task}`,
        task,
        kind: "retro",
        session: "",
        started_at: "2026-12-10T10:00:00Z",
        ended_at: "2026-12-10T11:00:00Z",
        result: "failed",
        report: null,
      },
    ],
  };
}

function pageOf(rows: readonly object[], url: URL) {
  const [limit, offset] = ["limit", "offset"].map((name) => Number(url.searchParams.get(name)));
  return Response.json({
    items: rows.slice(offset, (offset ?? 0) + (limit ?? 0)),
    total: rows.length,
    limit,
    offset,
  });
}

const outDirectory = temporaryDirectories("forward-count");

async function collected(tasksOfRead: (read: number) => readonly object[]) {
  const stepReads: string[] = [];
  using server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const { pathname, search, searchParams } = new URL(request.url);
      if (pathname === "/api/v1/issues") return Response.json([{ key: "DEMO-1" }]);
      if (pathname === "/api/v1/issues/DEMO-1/events") return Response.json([]);
      if (pathname === "/api/v2/issues/DEMO-1/step-tasks") {
        const tasks = tasksOfRead(stepReads.length);
        stepReads.push(search);
        const limit = Number(searchParams.get("limit"));
        const offset = Number(searchParams.get("offset"));
        const items = tasks.slice(offset, offset + limit);
        return Response.json({ items, total: tasks.length, limit, offset });
      }
      return Response.json({ code: "NO_ROUTE", error: "no such route" }, { status: 404 });
    },
  });
  const out = outDirectory();
  await collect({
    dispatchUrl: server.url.origin,
    token: "stand-in",
    githubApiUrl: server.url.origin,
    githubToken: "stand-in",
    projects: ["DEMO"],
    from: "2026-12-10",
    to: "2026-12-10",
    now: new Date("2026-12-12T00:00:00Z"),
    transcripts: { kind: "none" },
    reasons: "none",
    out,
    sleep: async () => {},
  });
  const read = (name: string) => readFileSync(path.join(out, name), "utf8");
  return {
    stepReads,
    returns: read("returns.jsonl")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => (JSON.parse(line) as { task: string }).task),
    unknown: (JSON.parse(read("batch.json")) as { unknown: unknown }).unknown,
  };
}

const RETURNED = Array.from({ length: 201 }, (_, index) => taskWithFailedRetro(`t${index + 1}`));

test("a return of a task past the first page of an issue's tasks is counted", async () => {
  const quiet = RETURNED.slice(0, 200).map((task) => ({ ...task, steps: [] }));

  expect(await collected(() => [...quiet, taskWithFailedRetro("t201")])).toEqual({
    stepReads: ["?limit=200&offset=0", "?limit=200&offset=199"],
    returns: ["t201"],
    unknown: [],
  });
});

test("an issue whose tasks change during every reading leaves its project's day unknown", async () => {
  const changing = (read: number) =>
    read % 2 === 0 ? RETURNED : [...RETURNED.slice(1), taskWithFailedRetro("t1")];

  const { stepReads, returns, unknown } = await collected(changing);

  expect(stepReads).toHaveLength(6);
  expect(returns).toEqual([]);
  expect(unknown).toEqual([{ project: "DEMO", day: "2026-12-10" }]);
});
