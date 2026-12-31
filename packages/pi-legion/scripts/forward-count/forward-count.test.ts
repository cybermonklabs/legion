import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { collect, headOf, parseSession, transcriptReadOf } from "./forward-count";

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
