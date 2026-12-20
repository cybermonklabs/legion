import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import type { CtxResult, RunCtx } from "../graph/ctx.ts";
import type { GraphEntry, GraphVerdict } from "../graph/entry.ts";
import {
  agreementOf,
  type DatedFacts,
  datedFacts,
  gitHistory,
  githubHistory,
  type Outcome,
  type OutcomeEvent,
  outcomeEvents,
  outcomeOf,
  type RecordVersion,
  renderHeader,
  type UndatedOutcome,
  verdictOutcomes,
} from "../graph/outcome.ts";
import { Unreadable } from "../graph/source.ts";

const directories = temporaryDirectories("graph-outcome");

const WHO = { person: "Ada Lovelace", github: "ada", email: "ada@example.org" };
const T0 = "2026-11-10T00:00:00Z";
const T1 = "2026-11-11T00:00:00Z";
const T1plus = "2026-11-11T12:00:00.000Z";
const T2 = "2026-11-12T00:00:00Z";
const T3 = "2026-11-13T00:00:00Z";

interface Fields {
  status: string;
  owner?: string;
  waiting_on?: string[];
  sources: string[];
  tracked_by?: string[];
}

function recordText(fields: Fields): string {
  const lines = ["---", "type: question", 'title: "Does Ada Lovelace review acme/graph#4?"'];
  lines.push(`status: ${fields.status}`);
  if (fields.owner !== undefined) lines.push(`owner: ${JSON.stringify(fields.owner)}`);
  if (fields.waiting_on !== undefined) {
    lines.push("waiting_on:", ...fields.waiting_on.map((name) => `  - ${JSON.stringify(name)}`));
  }
  if (fields.tracked_by !== undefined) {
    lines.push("tracked_by:", ...fields.tracked_by.map((url) => `  - ${JSON.stringify(url)}`));
  }
  lines.push("quotes:");
  for (const source of fields.sources) {
    lines.push(
      '  - quote: "Can you look?"',
      `    source: ${JSON.stringify(source)}`,
      "    tier: 1"
    );
  }
  lines.push("---", "", "Body.", "");
  return lines.join("\n");
}

let commits = 0;
function version(at: string, fields: Fields): RecordVersion {
  commits += 1;
  return { commit: `c${commits}`, at, session: null, text: recordText(fields) };
}

const OPENING = "slack:C1/0";

function open(_path: string, at: string): RecordVersion {
  return version(at, { status: "open", owner: "Ada Lovelace", sources: [OPENING] });
}

function closedCiting(at: string, pointer: string): RecordVersion {
  return version(at, { status: "answered", owner: "Ada Lovelace", sources: [OPENING, pointer] });
}

function tracked(at: string, url: string): RecordVersion {
  return version(at, {
    status: "open",
    owner: "Ada Lovelace",
    sources: [OPENING],
    tracked_by: [url],
  });
}

function ownedBy(at: string, name: string, pointer: string): RecordVersion {
  return version(at, { status: "open", owner: name, sources: [OPENING, pointer] });
}

function facts(
  messages: Record<string, { ts: string; author: string }>,
  issues: Record<string, { open: boolean; created_at: string }> = {},
  done: Record<string, string> = {}
): DatedFacts {
  return {
    message: async (pointer) => messages[pointer] ?? null,
    issueAt: async (url) => issues[url] ?? null,
    answer: async () => null,
    doneAt: async (url) => done[url] ?? null,
  };
}

function shadowFinal(item: string, verdict: GraphVerdict, at: string): GraphEntry {
  return {
    kind: "graph_items",
    id: `e-${item}`,
    at,
    session: "judge-session",
    item,
    revision: "0".repeat(64),
    roles: ["owner"],
    mode: "shadow",
    state: "final",
    verdict,
    act: null,
    evidence: [],
    reason: "",
    sha_after: null,
    sha_expected: null,
    reverse: null,
  };
}

function ev(outcome: Outcome, from: string, cut: string): OutcomeEvent {
  const at = new Date(Date.parse(cut) + 1000).toISOString();
  return { path: "q/a.md", outcome, from, cut, at, commit: "c", evidence: [] };
}

test("another person's settling message gives hand_on before it and close after it", async () => {
  const r = await outcomeEvents(
    "q/a.md",
    [open("q/a.md", "2026-11-10T00:00:00Z"), closedCiting("2026-11-12T00:00:00Z", "slack:C1/1")],
    WHO,
    facts({ "slack:C1/1": { ts: "2026-11-11T00:00:00Z", author: "Grace Hopper" } })
  );
  expect(r.events.map((e) => [e.outcome, e.from, e.cut])).toEqual([
    ["hand_on", "2026-11-10T00:00:00Z", "2026-11-10T23:59:59Z"],
    ["close", "2026-11-11T00:00:00Z", "2026-11-11T23:59:59Z"],
  ]);
});

test("the owner's own message gives ask before it and close after it", async () => {
  const r = await outcomeEvents(
    "q/a.md",
    [open("q/a.md", T0), closedCiting(T2, "slack:C1/2")],
    WHO,
    facts({ "slack:C1/2": { ts: T1, author: "ada" } })
  );
  expect(r.events.map((e) => e.outcome)).toEqual(["ask", "close"]);
});

test("of two answers in one closing commit, a verdict is scored against the outcome in force at its time", async () => {
  const beforeT1 = "2026-11-10T12:00:00.000Z";
  const outcomes = async (answers: Record<string, { ts: string; author: string }>) => {
    // The commit cites slack:C1/2 first; the two cases date it after and before slack:C1/1, so
    // neither the first-cited nor the last-cited answer is always the earlier one.
    const closing = version(T3, {
      status: "answered",
      owner: "Ada Lovelace",
      sources: [OPENING, "slack:C1/2", "slack:C1/1"],
    });
    const { events } = await outcomeEvents(
      "q/a.md",
      [open("q/a.md", T0), closing],
      WHO,
      facts(answers)
    );
    return {
      events,
      scored: (at: string) =>
        outcomeOf(shadowFinal("q/a.md", "close", at), events)?.outcome ?? null,
    };
  };

  // The owner answered at T1 and Grace Hopper at T2.
  const ownerFirst = await outcomes({
    "slack:C1/1": { ts: T1, author: "ada" },
    "slack:C1/2": { ts: T2, author: "Grace Hopper" },
  });
  expect(ownerFirst.scored(T1plus)).toBe("close");
  expect(ownerFirst.scored(beforeT1)).toBe("ask");
  // The mirror: Grace Hopper answered at T1, cited first, and the owner at T2, cited last.
  const otherFirst = await outcomes({
    "slack:C1/2": { ts: T1, author: "Grace Hopper" },
    "slack:C1/1": { ts: T2, author: "ada" },
  });
  expect(otherFirst.scored(T1plus)).toBe("close");
  expect(otherFirst.scored(beforeT1)).toBe("hand_on");
  // No ask or hand_on case reaches past the first answer, so the backtest never judges a packet
  // that holds that answer against an act no longer in force.
  for (const { events } of [ownerFirst, otherFirst]) {
    expect(
      events.filter((e) => e.outcome !== "close" && Date.parse(e.cut) >= Date.parse(T1))
    ).toEqual([]);
  }
});

test("a pull request merged before another person's answer settles the record from its merge", async () => {
  const pull = "https://github.com/acme/graph/pull/4";
  const closing = version(T3, {
    status: "answered",
    owner: "Ada Lovelace",
    sources: [OPENING, "slack:C1/2", pull],
  });
  const { events } = await outcomeEvents(
    "q/a.md",
    [open("q/a.md", T0), closing],
    WHO,
    facts({ "slack:C1/2": { ts: T2, author: "Grace Hopper" } }, {}, { [pull]: T1 })
  );
  const scored = (at: string) =>
    outcomeOf(shadowFinal("q/a.md", "close", at), events)?.outcome ?? null;
  expect(scored(T1plus)).toBe("close");
  // Control: before the merge, the answer's hand_on is in force.
  expect(scored("2026-11-10T12:00:00.000Z")).toBe("hand_on");
});

test("a tracked_by issue that was open at the cut gives link", async () => {
  const r = await outcomeEvents(
    "c/a.md",
    [open("c/a.md", T0), tracked(T2, "https://dispatch.example/issues/ACME-3")],
    WHO,
    facts({}, { "https://dispatch.example/issues/ACME-3": { open: true, created_at: T1 } })
  );
  expect(r.events).toEqual([expect.objectContaining({ outcome: "link", from: T1 })]);
});

test("an owner change gives hand_on", async () =>
  expect(
    (
      await outcomeEvents(
        "c/a.md",
        [open("c/a.md", T0), ownedBy(T2, "Grace Hopper", "slack:C1/3")],
        WHO,
        facts({ "slack:C1/3": { ts: T1, author: "Grace Hopper" } })
      )
    ).events.map((e) => e.outcome)
  ).toEqual(["hand_on"]));

test("a version the proxy wrote is not an outcome", async () =>
  expect(
    (
      await outcomeEvents(
        "q/a.md",
        [
          open("q/a.md", T0),
          { ...closedCiting(T2, "slack:C1/2"), session: "owner-proxy.graph_items.e1" },
        ],
        WHO,
        // A dated message, so only the proxy rule keeps the step from being an outcome.
        facts({ "slack:C1/2": { ts: T1, author: "ada" } })
      )
    ).events
  ).toEqual([]));

test("an undatable settling source gives no event and is counted with the version that shows it", async () =>
  expect(
    await outcomeEvents(
      "q/a.md",
      [open("q/a.md", T0), closedCiting(T2, "slack:C1/9")],
      WHO,
      facts({})
    )
  ).toEqual({
    events: [],
    undated: [
      expect.objectContaining({ path: "q/a.md", from: T0, at: T2, evidence: ["slack:C1/9"] }),
    ],
  }));

test("an ask or hand_on cut is never after the version that shows the outcome", async () => {
  // ctx dates the source after the commit that cites it, as a calendar event's start can be.
  const r = await outcomeEvents(
    "q/a.md",
    [open("q/a.md", T0), closedCiting(T2, "slack:C1/1")],
    WHO,
    facts({ "slack:C1/1": { ts: T3, author: "Grace Hopper" } })
  );
  expect(r.events.map((e) => [e.outcome, e.from, e.cut])).toEqual([
    ["hand_on", T0, "2026-11-11T23:59:59Z"],
  ]);
});

test("a render header needs the thread suffix ctx always writes, so a quoted log line is no header", () => {
  expect(renderHeader("[2026-11-09T12:00:00Z] deploy failed")).toBeNull();
  expect(renderHeader("[2026-11-10T01:00:00+00:00] Grace Hopper [top-level]")).toEqual({
    ts: "2026-11-10T01:00:00+00:00",
    author: "Grace Hopper",
  });
  expect(
    renderHeader("[2026-11-10T02:00:00+00:00] Ada Lovelace [reply in thread 1700000000.000100]")
  ).toEqual({ ts: "2026-11-10T02:00:00+00:00", author: "Ada Lovelace" });
});

test("a verdict whose record had an outcome with no date within 7 days counts as undated, never as no outcome", async () => {
  const undated: UndatedOutcome = {
    path: "q/a.md",
    from: T0,
    at: T2,
    commit: "c",
    evidence: ["slack:C1/9"],
  };
  const reading = agreementOf(
    await verdictOutcomes(
      [shadowFinal("q/a.md", "close", T1plus)],
      async () => ({ events: [], undated: [undated] }),
      { from: T0, to: T3 }
    )
  );
  expect(reading).toMatchObject({ total: 0, none: 0, undated: 1 });
  // Control: the same outcome shown more than 7 days after the verdict is no outcome within 7 days.
  const late = agreementOf(
    await verdictOutcomes(
      [shadowFinal("q/a.md", "close", T1plus)],
      async () => ({ events: [], undated: [{ ...undated, at: "2026-11-20T00:00:00Z" }] }),
      { from: T0, to: T3 }
    )
  );
  expect(late).toMatchObject({ total: 0, none: 1, undated: 0 });
});

test("the agreement scores the event whose span holds the verdict, and counts none apart", async () => {
  const reading = agreementOf(
    await verdictOutcomes(
      [shadowFinal("q/a.md", "close", T1plus), shadowFinal("q/b.md", "link", T1)],
      async (p) => ({
        events: p === "q/a.md" ? [ev("hand_on", T0, T1), ev("close", T1, T2)] : [],
        undated: [],
      }),
      { from: T0, to: T3 }
    )
  );
  expect(reading).toMatchObject({ agreed: 1, total: 1, none: 1 });
});

test("two identical quotes give the same events as one", async () => {
  const messages = facts({ "slack:C1/1": { ts: T1, author: "Grace Hopper" } });
  const once = await outcomeEvents(
    "q/a.md",
    [open("q/a.md", T0), closedCiting(T2, "slack:C1/1")],
    WHO,
    messages
  );
  const twice = await outcomeEvents(
    "q/a.md",
    [
      open("q/a.md", T0),
      version(T2, {
        status: "answered",
        owner: "Ada Lovelace",
        sources: [OPENING, "slack:C1/1", "slack:C1/1"],
      }),
    ],
    WHO,
    messages
  );
  const spans = (r: { events: OutcomeEvent[] }) =>
    r.events.map((e) => [e.outcome, e.from, e.cut, e.evidence]);
  expect(spans(twice)).toEqual(spans(once));
  expect(twice.events).toHaveLength(2);
});

test("the agreement counts a record whose events cannot be read as unreadable, never as no outcome", async () => {
  const reading = agreementOf(
    await verdictOutcomes(
      [shadowFinal("q/a.md", "close", T1plus), shadowFinal("q/b.md", "link", T1)],
      async (p) => {
        if (p === "q/b.md") throw new Unreadable("the history of q/b.md cannot be read");
        return { events: [ev("close", T1, T2)], undated: [] };
      },
      { from: T0, to: T3 }
    )
  );
  expect(reading).toMatchObject({ agreed: 1, total: 1, none: 0, unreadable: 1 });
});

interface FixtureCommit {
  at: string;
  message: string;
  /** Each path's new text, or null to remove the path. */
  files: Record<string, string | null>;
}

/**
 * A repository of `commits`, made with one `git fast-import` so each commit has a fixed time;
 * returns each commit's sha in order.
 */
function fixtureRepository(dir: string, home: string, commits: FixtureCommit[]): string[] {
  const env = { PATH: process.env.PATH ?? "/usr/bin:/bin", ...versionControlEnvironment(home) };
  const data = (text: string) => `data ${Buffer.byteLength(text)}\n${text}\n`;
  const stream = commits
    .map((c, i) => {
      const files = Object.entries(c.files).map(([path, text]) =>
        text === null ? `D ${path}\n` : `M 100644 inline ${path}\n${data(text)}`
      );
      const seconds = Date.parse(c.at) / 1000;
      return `commit refs/heads/main\nmark :${i + 1}\ncommitter Ada Lovelace <ada@example.org> ${seconds} +0000\n${data(c.message)}${files.join("")}\n`;
    })
    .join("");
  const marks = join(home, "marks");
  for (const [args, stdin] of [
    [["init", "-q", "-b", "main"], undefined],
    [["fast-import", "--quiet", `--export-marks=${marks}`], stream],
  ] as const) {
    const r = Bun.spawnSync(["git", ...args], {
      cwd: dir,
      env,
      stdin: stdin === undefined ? undefined : Buffer.from(stdin),
    });
    if (r.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${r.stderr.toString()}`);
  }
  const shas = new Map(
    readFileSync(marks, "utf8")
      .trim()
      .split("\n")
      .map((line) => line.split(" ") as [string, string])
  );
  return commits.map((_, i) => shas.get(`:${i + 1}`) as string);
}

// Each git start goes through the operator's shims, which can take a second, so 30 s.
test("gitHistory reads each version of a path, oldest first, with its time and Session line", async () => {
  const clone = directories("clone");
  const [first, , second] = fixtureRepository(clone, directories("home"), [
    { at: T0, message: "open it", files: { "a.md": "first\n" } },
    { at: "2026-11-10T12:00:00Z", message: "another record", files: { "b.md": "other\n" } },
    {
      at: T2,
      message: "close it\n\nSession: owner-proxy.graph_items.e1",
      files: { "a.md": "second\n" },
    },
    { at: "2026-11-12T12:00:00Z", message: "remove it", files: { "a.md": null } },
  ]);

  expect(await gitHistory(clone)("a.md", "1970-01-01T00:00:00Z", T3)).toEqual([
    { commit: first, at: T0, session: null, text: "first\n" },
    { commit: second, at: T2, session: "owner-proxy.graph_items.e1", text: "second\n" },
  ]);
  expect((await gitHistory(clone)("a.md", T1, T3)).map((v) => v.commit)).toEqual([second]);
}, 30_000);

test("githubHistory pages the commits of a window and reads each version at its commit", async () => {
  const requests: string[] = [];
  const content = (text: string) => ({
    content: Buffer.from(text).toString("base64"),
    encoding: "base64",
  });
  const history = githubHistory("acme/graph", async (path) => {
    requests.push(path);
    if (path.startsWith("repos/acme/graph/commits?")) {
      return {
        status: 200,
        body: [
          {
            sha: "b2",
            commit: {
              committer: { date: T2 },
              message: "close\n\nSession: owner-proxy.graph_items.e1",
            },
          },
          { sha: "a1", commit: { committer: { date: T0 }, message: "open" } },
        ],
      };
    }
    if (path === "repos/acme/graph/contents/questions/a.md?ref=a1")
      return { status: 200, body: content("first\n") };
    if (path === "repos/acme/graph/contents/questions/a.md?ref=b2")
      return { status: 200, body: content("second\n") };
    return { status: 404, body: {} };
  });

  expect(await history("questions/a.md", "1970-01-01T00:00:00Z", T3)).toEqual([
    { commit: "a1", at: T0, session: null, text: "first\n" },
    { commit: "b2", at: T2, session: "owner-proxy.graph_items.e1", text: "second\n" },
  ]);
  const listing = new URLSearchParams((requests[0] as string).split("?")[1]);
  expect([listing.get("path"), listing.get("since"), listing.get("until")]).toEqual([
    "questions/a.md",
    "1970-01-01T00:00:00Z",
    T3,
  ]);
});

function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

test("datedFacts dates a pointer by its first render header and reads an issue as of a time", async () => {
  const dispatchPaths: string[] = [];
  const run: RunCtx = async (args) =>
    ok(
      JSON.stringify({
        version: 1,
        command: "resolve",
        data: {
          results: [
            {
              pointer: args.at(-1),
              text: "[2026-11-11T09:30:00+00:00] ada [reply in thread 1700000000.000100]\nDone.\n\n[2026-11-11T10:00:00+00:00] Grace Hopper [top-level]\nThanks.",
              error: null,
            },
          ],
        },
      })
    );
  const dated = datedFacts(
    run,
    async (path) => {
      dispatchPaths.push(path);
      if (path.startsWith("/api/v1/issues/ACME-3?")) {
        return { status: 200, body: { key: "ACME-3", status: "todo", created_at: T0 } };
      }
      if (path === "/api/v1/issues/ACME-4") {
        return { status: 200, body: { key: "ACME-4", status: "done", closed_at: T1 } };
      }
      return { status: 404, body: {} };
    },
    async (path) =>
      path === "repos/acme/graph/issues/4"
        ? { status: 200, body: { state: "closed", closed_at: T2, pull_request: { merged_at: T1 } } }
        : { status: 404, body: {} }
  );

  expect(await dated.message("slack:C1/1700000000.000100")).toEqual({
    ts: "2026-11-11T09:30:00Z",
    author: "ada",
  });
  expect(await dated.issueAt("https://dispatch.example/issues/ACME-3", T1)).toEqual({
    open: true,
    created_at: T0,
  });
  expect(new URLSearchParams((dispatchPaths[0] as string).split("?")[1]).get("as_of")).toBe(T1);
  expect(await dated.issueAt("https://dispatch.example/issues/ACME-404", T1)).toBeNull();
  expect(await dated.doneAt("https://github.com/acme/graph/pull/4")).toBe(T1);
  expect(await dated.doneAt("https://dispatch.example/issues/ACME-4")).toBe(T1);
});

test("datedFacts throws Unreadable for a read that fails, and answers null only for a source that answered with no date", async () => {
  const timedOut: RunCtx = async () => ({ code: null, stdout: "", stderr: "", timedOut: true });
  const failed: RunCtx = async () => ({
    code: 1,
    stdout: "",
    stderr: "error: the server did not answer",
    timedOut: false,
  });
  // ctx prints its resolve envelope either way, and exits 1 when any result holds an error: a
  // pointer it cannot find, a pointer it cannot parse, or a source that failed.
  const resolvedAs =
    (text: string | null, error: string | null): RunCtx =>
    async () => ({
      code: error === null ? 0 : 1,
      stdout: JSON.stringify({
        version: 1,
        command: "resolve",
        data: { results: [{ input: "slack:C1/1", pointer: "slack:C1/1", text, error }] },
      }),
      stderr: "",
      timedOut: false,
    });
  const answering =
    (status: number, body: unknown = {}) =>
    async () => ({ status, body });
  const refusing = async (): Promise<{ status: number; body: unknown }> => {
    throw new Error("connection refused");
  };
  const unreadable = expect.any(Unreadable);
  const ISSUE = "https://dispatch.example/issues/ACME-3";
  const ASK = "dispatch://ACME-3/ask/0193aaaa-0000-7000-8000-000000000001";
  const PR = "https://github.com/acme/graph/pull/4";
  const none = answering(404);

  for (const run of [timedOut, failed]) {
    await expect(datedFacts(run, none, none).message("slack:C1/1")).rejects.toEqual(unreadable);
  }
  expect(
    await datedFacts(resolvedAs(null, "not found"), none, none).message("slack:C1/1")
  ).toBeNull();
  for (const error of [
    "invalid or unregistered pointer",
    "source slack resolve failed: the server answered 502",
  ]) {
    await expect(
      datedFacts(resolvedAs(null, error), none, none).message("slack:C1/1")
    ).rejects.toEqual(new Unreadable(`ctx resolve slack:C1/1: ${error}`));
  }
  expect(
    await datedFacts(resolvedAs("no header here", null), none, none).message("slack:C1/1")
  ).toBeNull();

  for (const get of [answering(500), refusing, answering(200, { key: "ACME-3" })]) {
    await expect(datedFacts(failed, get, none).issueAt(ISSUE, T1)).rejects.toEqual(unreadable);
  }
  expect(await datedFacts(failed, none, none).issueAt(ISSUE, T1)).toBeNull();

  await expect(datedFacts(failed, answering(503), none).answer(ASK)).rejects.toEqual(unreadable);
  expect(await datedFacts(failed, none, none).answer(ASK)).toBeNull();
  const unanswered = answering(200, { ask: { id: "0193aaaa", state: "open", answer: null } });
  expect(await datedFacts(failed, unanswered, none).answer(ASK)).toBeNull();

  await expect(datedFacts(failed, none, answering(403)).doneAt(PR)).rejects.toEqual(unreadable);
  // GitHub answers 404 for a private repository the token cannot see, as for an item that does not
  // exist, so its 404 is unreadable; Dispatch answers 404 only for an item that does not exist.
  await expect(datedFacts(failed, none, none).doneAt(PR)).rejects.toEqual(
    new Unreadable(
      "repos/acme/graph/issues/4 answered 404, which GitHub also answers for a private repository the token cannot see"
    )
  );
  expect(
    await datedFacts(failed, none, answering(200, { state: "open", closed_at: null })).doneAt(PR)
  ).toBeNull();
  await expect(datedFacts(failed, answering(500), none).doneAt(ISSUE)).rejects.toEqual(unreadable);
  expect(await datedFacts(failed, none, none).doneAt(ISSUE)).toBeNull();
  const todo = answering(200, { key: "ACME-3", status: "todo", closed_at: null });
  expect(await datedFacts(failed, todo, none).doneAt(ISSUE)).toBeNull();

  // A read that fails stops the record's classification; it is never counted as undated.
  await expect(
    outcomeEvents(
      "q/a.md",
      [open("q/a.md", T0), closedCiting(T2, "slack:C1/1")],
      WHO,
      datedFacts(failed, none, none)
    )
  ).rejects.toEqual(unreadable);
});
