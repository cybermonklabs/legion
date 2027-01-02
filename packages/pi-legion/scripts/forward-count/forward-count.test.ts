import { describe, expect, mock, test } from "bun:test";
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
  summaryOf,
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

const scratch = temporaryDirectories("forward-count");

describe("collect and resolve with local readers", () => {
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
      case "/api/v2/projects":
        return Response.json({ items: [{ key: "ACME" }], total: 1, limit: 200, offset: 0 });
      case "/api/v2/issues":
        return Response.json({
          items: url.searchParams.get("project") === "ACME" ? [{ key: ISSUE }] : [],
          next: null,
        });
      case `/api/v2/issues/${ISSUE}/step-tasks`:
        return Response.json({ items: tasks, total: tasks.length, limit: 200, offset: 0 });
      case `/api/v2/issues/${ISSUE}/events`:
        return Response.json({ items: [], total: 0, limit: 200, offset: 0 });
      case `/api/v1/issues/${ISSUE}/messages`:
        return Response.json([]);
      case `/api/v1/issues/${ISSUE}/comments`:
        return Response.json(
          moves.map(({ record, from, reason }) => ({
            created_at: record.ended_at,
            body: `Legion moved this issue from ${from} back to implementing at the ${record.role}'s request: ${reason}`,
          }))
        );
      case `/api/v1/issues/${ISSUE}/coverage`:
        return Response.json({ requirements: [] });
      case `/api/v2/issues/${ISSUE}/checks`:
        return Response.json({
          items: [
            { block_id: "manual-proof", pass_stands: { answer: "yes" } },
            {
              block_id: REQUIRED,
              ci_check: REQUIRED,
              pass_stands: { answer: "no", reason: "fail" },
            },
          ],
          total: 2,
          limit: 200,
          offset: 0,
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

const listedProjects = () =>
  Response.json({ items: [{ key: "DEMO" }], total: 1, limit: 200, offset: 0 });

async function collected(
  tasksOfRead: (read: number) => readonly object[],
  asked: readonly string[] = ["DEMO"],
  projectList: () => Response = listedProjects
) {
  const stepReads: string[] = [];
  using server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const { pathname, search, searchParams } = new URL(request.url);
      if (pathname === "/api/v2/projects") return projectList();
      if (pathname === "/api/v2/issues") {
        if (searchParams.get("project") !== "DEMO") return Response.json({ items: [], next: null });
        return Response.json(
          searchParams.has("page_token")
            ? { items: [{ key: "DEMO-1" }], next: null }
            : { items: [], next: `${pathname}${search}&page_token=2` }
        );
      }
      if (pathname === "/api/v2/issues/DEMO-1/events") return Response.json({ items: [] });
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
  const out = scratch();
  await collect({
    dispatchUrl: server.url.origin,
    token: "stand-in",
    githubApiUrl: server.url.origin,
    githubToken: "stand-in",
    projects: [...asked],
    from: "2026-12-10",
    to: "2026-12-10",
    now: new Date("2026-12-12T00:00:00Z"),
    transcripts: { kind: "none" },
    reasons: "none",
    out,
    sleep: async () => {},
  });
  const read = (name: string) => readFileSync(path.join(out, name), "utf8");
  const { lastStepsPassed, unknown } = JSON.parse(read("batch.json")) as {
    lastStepsPassed: { project: string; count: number }[];
    unknown: { project: string; day: string }[];
  };
  return {
    stepReads,
    lastStepsPassed,
    returns: read("returns.jsonl")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => (JSON.parse(line) as { task: string }).task),
    unknown,
  };
}

const RETURNED = Array.from({ length: 201 }, (_, index) => taskWithFailedRetro(`t${index + 1}`));

test("a return of a task past the first page of an issue's tasks is counted", async () => {
  const quiet = RETURNED.slice(0, 200).map((task) => ({ ...task, steps: [] }));

  expect(await collected(() => [...quiet, taskWithFailedRetro("t201")])).toMatchObject({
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

const passedRetro = () => {
  const task = taskWithFailedRetro("t1");
  return [{ ...task, steps: task.steps.map((step) => ({ ...step, result: "passed" })) }];
};

test.each([
  ["pass", ["DEMO"], []],
  ["unknown", ["DEMO", "HIDDEN"], [{ project: "HIDDEN", day: "2026-12-10" }]],
])(
  "the window of a project that passed reads %s with the projects %j",
  async (verdict, asked, missing) => {
    const projectList = mock(listedProjects);
    const { lastStepsPassed, returns, unknown } = await collected(passedRetro, asked, projectList);

    expect(projectList).toHaveBeenCalledTimes(1);
    expect(returns).toEqual([]);
    expect(unknown).toEqual(missing);
    expect(
      summaryOf({
        returns: [],
        lastStepsPassed: lastStepsPassed.reduce((total, { count }) => total + count, 0),
        unknown,
      })
    ).toContain(`verdict: ${verdict}\n`);
  }
);

test("a reader who is refused the list of projects knows nothing of the project", async () => {
  const { lastStepsPassed, unknown } = await collected(passedRetro, ["DEMO"], () =>
    Response.json({ code: "RESTRICTED_MEMBER", error: "not open to this member" }, { status: 403 })
  );

  expect(lastStepsPassed).toEqual([{ project: "DEMO", count: 0 }]);
  expect(unknown).toEqual([{ project: "DEMO", day: "2026-12-10" }]);
});
