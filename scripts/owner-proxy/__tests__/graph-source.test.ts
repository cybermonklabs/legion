import { expect, test } from "bun:test";
import type { GraphConfig } from "../graph/config.ts";
import type { CtxResult, RunCtx } from "../graph/ctx.ts";
import type { GraphEntry } from "../graph/entry.ts";
import { type DispatchGet, readGraphAsks, readGraphItems } from "../graph/source.ts";

const PERSON = "Ada Lovelace";

const cfg: GraphConfig = {
  mode: "shadow",
  declared: true,
  person: PERSON,
  server: "http://ctx.example-tailnet.ts.net",
  repository: "acme/graph",
  recordsProject: "ACME",
  ownerEmail: "ada@example.org",
  ownerGithub: "ada",
  verdictDueMs: 86_400_000,
  metricsProject: "",
};

function item(path: string, over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    path,
    sha256: "a".repeat(64),
    kind: path.startsWith("questions/") ? "question" : "commitment",
    status: "open",
    owner: "unassigned",
    waiting_on: ["Ada Lovelace"],
    tracked_by: [],
    deadline: null,
    days_overdue: null,
    unreviewed: null,
    opened: "2026-11-02",
    title: `About ${path}`,
    ...over,
  };
}

function env(items: Record<string, unknown>[]): string {
  return JSON.stringify({ version: 1, command: "open", data: { items } });
}

type Answer = Record<string, unknown>[] | Partial<CtxResult>;

function answerOf(answer: Answer | undefined): CtxResult {
  const ok = { code: 0, stdout: env([]), stderr: "", timedOut: false };
  if (answer === undefined) return ok;
  if (Array.isArray(answer)) return { ...ok, stdout: env(answer) };
  return { ...ok, ...answer };
}

function run(stubs: {
  owner?: Answer;
  waiting_on?: Answer;
  show?: Record<string, string | Record<string, unknown> | null>;
}): RunCtx {
  return async (args) => {
    if (args[1] === "open" && args[2] === "--owner") return answerOf(stubs.owner);
    if (args[1] === "open" && args[2] === "--waiting-on") return answerOf(stubs.waiting_on);
    if (args[1] === "record" && args[2] === "show") {
      const shown = stubs.show?.[args[3] as string];
      if (shown === undefined || shown === null) {
        return { code: 1, stdout: "", stderr: "no such record", timedOut: false };
      }
      const frontmatter = typeof shown === "string" ? { status: shown } : shown;
      const data = { path: args[3], sha256: "b".repeat(64), text: "", frontmatter };
      return {
        code: 0,
        stdout: JSON.stringify({ version: 1, command: "record show", data }),
        stderr: "",
        timedOut: false,
      };
    }
    throw new Error(`unexpected ctx ${args.join(" ")}`);
  };
}

function recorder(): {
  run: RunCtx;
  argv: (readonly string[])[];
  timeouts: number[];
} {
  const argv: (readonly string[])[] = [];
  const timeouts: number[] = [];
  return {
    argv,
    timeouts,
    run: async (args, options) => {
      argv.push(args);
      timeouts.push(options.timeoutMs);
      return answerOf(undefined);
    },
  };
}

test("joins the two reads by path and keeps both roles", async () => {
  const r = await readGraphItems(
    PERSON,
    run({
      owner: [item("commitments/a.md")],
      waiting_on: [item("commitments/a.md"), item("questions/b.md")],
    }),
    null
  );
  expect(r).toEqual({
    ok: true,
    owner: ["commitments/a.md"],
    waiting_on: ["commitments/a.md", "questions/b.md"],
    items: [
      expect.objectContaining({ path: "commitments/a.md", roles: ["owner", "waiting_on"] }),
      expect.objectContaining({ path: "questions/b.md", roles: ["waiting_on"], kind: "question" }),
    ],
  });
});

test("runs ctx --json open --owner and --waiting-on with the graph person", async () => {
  const calls = recorder();
  await readGraphItems(PERSON, calls.run, null);
  expect(calls.argv).toEqual([
    ["--json", "open", "--owner", "Ada Lovelace"],
    ["--json", "open", "--waiting-on", "Ada Lovelace"],
  ]);
  expect(calls.timeouts).toEqual([60_000, 60_000]);
});

test.each([
  ["a non-zero exit", { code: 1 }, "ctx open --owner exited 1"],
  ["a timeout", { timedOut: true, code: null }, "ctx open --owner ran past 60 s"],
  [
    "text that is not JSON",
    { stdout: "nothing open" },
    "ctx open --owner printed no JSON envelope",
  ],
  [
    "another command's envelope",
    { stdout: '{"version":1,"command":"search","data":{}}' },
    "ctx open --owner printed no JSON envelope",
  ],
  [
    "an item without sha256",
    { stdout: env([{ ...item("questions/q.md"), sha256: undefined }]) },
    "ctx open gives no sha256: the ctx client or server is older than the content-hash guard",
  ],
] as [string, Partial<CtxResult>, string][])("%s is unreadable", async (_name, owner, reason) => {
  expect(await readGraphItems(PERSON, run({ owner }), null)).toEqual({ ok: false, reason });
});

test("zero after nonzero is unreadable", async () => {
  expect(
    await readGraphItems(
      PERSON,
      run({ owner: [], waiting_on: [], show: { "questions/b.md": "open" } }),
      { owner: [], waiting_on: ["questions/b.md"] }
    )
  ).toEqual({
    ok: false,
    reason:
      "ctx open --waiting-on read 0 items where it read 1 before, and questions/b.md still reads open",
  });
});

test("zero after nonzero is readable when each previous path is closed", async () => {
  expect(
    await readGraphItems(
      PERSON,
      run({ owner: [], waiting_on: [], show: { "questions/b.md": "answered" } }),
      { owner: [], waiting_on: ["questions/b.md"] }
    )
  ).toMatchObject({ ok: true, items: [] });
});

test("zero after nonzero stays unreadable while an earlier record reads open, even one handed on", async () => {
  const handedOn = { status: "open", owner: "unassigned", waiting_on: ["Grace Hopper"] };
  expect(
    await readGraphItems(
      PERSON,
      run({ owner: [], waiting_on: [], show: { "questions/b.md": handedOn } }),
      {
        owner: [],
        waiting_on: ["questions/b.md"],
      }
    )
  ).toEqual({
    ok: false,
    reason:
      "ctx open --waiting-on read 0 items where it read 1 before, and questions/b.md still reads open",
  });
});

test("zero after nonzero is unreadable when a previous record cannot be read", async () => {
  expect(
    await readGraphItems(PERSON, run({ owner: [], waiting_on: [], show: {} }), {
      owner: ["commitments/a.md"],
      waiting_on: [],
    })
  ).toEqual({
    ok: false,
    reason:
      "ctx open --owner read 0 items where it read 1 before, and ctx record show commitments/a.md exited 1: no such record",
  });
});

test("zero after nonzero stays unreadable while an earlier record shows no status", async () => {
  expect(
    await readGraphItems(
      PERSON,
      run({ owner: [], waiting_on: [], show: { "questions/b.md": {} } }),
      {
        owner: [],
        waiting_on: ["questions/b.md"],
      }
    )
  ).toEqual({
    ok: false,
    reason:
      "ctx open --waiting-on read 0 items where it read 1 before, and questions/b.md still reads with no status",
  });
});

test("a ctx failure keeps ctx's own error message in the reason", async () => {
  const owner = {
    code: 2,
    stdout: JSON.stringify({
      version: 1,
      command: "open",
      error: { message: "Connection refused (os error 111)" },
    }),
  };
  expect(await readGraphItems(PERSON, run({ owner }), null)).toEqual({
    ok: false,
    reason: "ctx open --owner exited 2: Connection refused (os error 111)",
  });
});

function get(stubs: {
  projects?: { key: string; default_assignee: string }[];
  open?: Record<string, unknown[] | number>;
  ask?: Record<string, Record<string, unknown>>;
}): DispatchGet {
  return async (path) => {
    const page = /^\/api\/v2\/projects\?include=default_assignee&limit=200&offset=(\d+)$/.exec(
      path
    );
    if (page !== null) {
      const rows = stubs.projects ?? [{ key: "ACME", default_assignee: "ada@example.org" }];
      const offset = Number(page[1]);
      return {
        status: 200,
        body: { items: rows.slice(offset, offset + 200), limit: 200, offset, total: rows.length },
      };
    }
    const open = /^\/api\/v1\/asks\/open\?project=([A-Z0-9]+)$/.exec(path);
    if (open !== null) {
      const rows = stubs.open?.[open[1] as string] ?? [];
      return typeof rows === "number"
        ? { status: rows, body: {} }
        : { status: 200, body: { asks: rows, count: rows.length } };
    }
    const one = /^\/api\/v1\/asks\/(.+)$/.exec(path);
    if (one !== null && stubs.ask?.[one[1] as string] !== undefined) {
      return { status: 200, body: { ask: { id: one[1], ...stubs.ask[one[1] as string] } } };
    }
    return { status: 404, body: {} };
  };
}

function finalAsk(path: string, askId: string, project: string): GraphEntry {
  return {
    kind: "graph_items",
    id: `e-${askId}`,
    at: "2026-12-10T00:00:00.000Z",
    session: "s",
    item: path,
    revision: "a".repeat(64),
    roles: ["waiting_on"],
    mode: "decide",
    state: "final",
    verdict: "ask",
    act: {
      type: "ask",
      ask_id: askId,
      project,
      reused: false,
      tracked_by: null,
      question: `Q\n\nOwner proxy graph item: ${path}`,
      options: [],
      drafts: [],
    },
    evidence: [],
    reason: "only the owner can send it",
    sha_after: null,
    sha_expected: null,
    reverse: null,
  };
}

test("asks: the records project's default assignee must be the owner", async () => {
  expect(
    await readGraphAsks(
      cfg,
      [],
      get({ projects: [{ key: "ACME", default_assignee: "grace@example.org" }] })
    )
  ).toEqual({
    ok: false,
    reason: "an ask on ACME reaches grace@example.org, not the owner ada@example.org",
  });
});

test("asks: the records project is found past the first page of projects", async () => {
  const others = Array.from({ length: 200 }, (_, n) => ({
    key: `P${n}`,
    default_assignee: "grace@example.org",
  }));
  const projects = [...others, { key: "ACME", default_assignee: "ada@example.org" }];
  expect(await readGraphAsks(cfg, [], get({ projects }))).toEqual({ ok: true, asks: new Map() });
});

test("asks: a projects answer that is no page is unreadable, never no assignee", async () => {
  const bare: DispatchGet = async () => ({
    status: 200,
    body: [{ key: "ACME", default_assignee: "ada@example.org" }],
  });
  expect(await readGraphAsks(cfg, [], bare)).toEqual({
    ok: false,
    reason: "/api/v2/projects?include=default_assignee&limit=200&offset=0 answered no page of rows",
  });
});

test("asks: an ask the kind made that left the open list is read once for its answer", async () => {
  const r = await readGraphAsks(
    cfg,
    [finalAsk("questions/b.md", "ask-1", "ACME")],
    get({
      open: { ACME: [] },
      ask: { "ask-1": { state: "answered", answer: { selected: ["Done"], text: "sent it" } } },
    })
  );
  expect(r).toEqual({
    ok: true,
    asks: new Map([
      [
        "ask-1",
        { id: "ask-1", open: false, state: "answered", selected: ["Done"], text: "sent it" },
      ],
    ]),
  });
});

test("asks: an ask the kind made that is still open reads as open", async () => {
  const r = await readGraphAsks(
    cfg,
    [finalAsk("questions/b.md", "ask-1", "ACME")],
    get({ open: { ACME: [{ id: "ask-1", state: null, question: "Q" }] } })
  );
  expect(r).toEqual({
    ok: true,
    asks: new Map([
      ["ask-1", { id: "ask-1", open: true, state: "open", selected: [], text: null }],
    ]),
  });
});

test("asks: a failed Dispatch read is unreadable, never no asks", async () => {
  expect(
    await readGraphAsks(
      cfg,
      [finalAsk("questions/q.md", "ask-1", "ACME")],
      get({ open: { ACME: 503 } })
    )
  ).toEqual({ ok: false, reason: "/api/v1/asks/open?project=ACME answered 503" });
});

test("an item whose sha256 is not 64 lowercase hex characters is unreadable", async () => {
  expect(
    await readGraphItems(PERSON, run({ owner: [item("questions/q.md", { sha256: "abc" })] }), null)
  ).toEqual({
    ok: false,
    reason: "ctx open gave questions/q.md a sha256 that is not 64 lowercase hex characters",
  });
});

test("asks: an ask off the open list that still reads open is not answered", async () => {
  const r = await readGraphAsks(
    cfg,
    [finalAsk("questions/b.md", "ask-1", "ACME")],
    get({ open: { ACME: [] }, ask: { "ask-1": { state: "open", answer: null } } })
  );
  expect(r).toEqual({
    ok: true,
    asks: new Map([
      ["ask-1", { id: "ask-1", open: true, state: "open", selected: [], text: null }],
    ]),
  });
});

test("asks: an answer without its list or its ask is unreadable, never no asks", async () => {
  const entries = [finalAsk("questions/q.md", "ask-1", "ACME")];
  const base = get({ open: { ACME: [] } });
  const noList: DispatchGet = async (path) =>
    path.startsWith("/api/v1/asks/open") ? { status: 200, body: { count: 0 } } : base(path);
  expect(await readGraphAsks(cfg, entries, noList)).toEqual({
    ok: false,
    reason: "/api/v1/asks/open?project=ACME answered no asks list",
  });
  const noAsk: DispatchGet = async (path) =>
    path === "/api/v1/asks/ask-1" ? { status: 200, body: {} } : base(path);
  expect(await readGraphAsks(cfg, entries, noAsk)).toEqual({
    ok: false,
    reason: "/api/v1/asks/ask-1 gave no ask ask-1 in state open, answered or resolved",
  });
});

test("a ctx process that cannot start is an unreadable source, not an unlogged exception", async () => {
  expect(
    await readGraphItems(
      PERSON,
      async () => {
        throw new Error("ctx unavailable");
      },
      null
    )
  ).toMatchObject({ ok: false, reason: expect.stringContaining("ctx unavailable") });
});

test("a malformed answered ask is unreadable instead of an answer with no selections", async () => {
  expect(
    await readGraphAsks(
      cfg,
      [finalAsk("questions/q.md", "ask-1", "ACME")],
      get({ ask: { "ask-1": { state: "answered", answer: { selected: "Done", text: null } } } })
    )
  ).toMatchObject({ ok: false, reason: expect.stringContaining("answer") });
});

test("a Dispatch transport failure is an unreadable source, not an unlogged exception", async () => {
  const result = await readGraphAsks(cfg, [], async () => {
    throw new Error("Dispatch unavailable");
  });
  expect(result).toMatchObject({
    ok: false,
    reason: expect.stringContaining("Dispatch unavailable"),
  });
});
