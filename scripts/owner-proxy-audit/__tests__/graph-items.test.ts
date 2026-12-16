import { beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { DispatchDocuments } from "../../owner-proxy/__tests__/fixtures/dispatch-documents.ts";
import type { CtxResult } from "../../owner-proxy/graph/ctx.ts";
import {
  type GraphEntry,
  parseGraphEntry,
  renderGraphEntry,
} from "../../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import { readRecordEntries, recordName, recordSlug } from "../../owner-proxy/graph/record-doc.ts";
import { type AuditDeps, gitRunner, main, OUTSIDE_SENDS, type ToolCall } from "../graph-items.ts";

// `bun test scripts/owner-proxy-audit` sets no measured --timeout, and the repository fixture's
// git runs pass Bun's 5 s on a loaded machine: this is a hang guard, not a verdict, for every row
// and hook of this file.
setDefaultTimeout(HANG_GUARD_MS);

const FIXTURES = join(import.meta.dir, "fixtures", "graph-items");
const fixture = (name: string) => readFileSync(join(FIXTURES, name), "utf8");

interface EventRow {
  id: number;
  created_at: string;
  [key: string]: unknown;
}
interface CommitRow {
  sha: string;
  commit: { message: string; committer: { date: string } };
}

const EVENTS: EventRow[] = JSON.parse(fixture("events.json"));
const COMMITS: CommitRow[] = JSON.parse(fixture("commits.json"));
const PLANTED: Record<string, ToolCall> = JSON.parse(fixture("outside-sends.json"));
const reads = (session: string) => fixture("reads-only.jsonl").replaceAll("SESSION_ID", session);

/** Judging sessions in shadow, and the sessions of decide: a parent and its two judges. */
const S_A = "019a0000-0000-7000-8000-0000000000a1";
const S_B = "019a0000-0000-7000-8000-0000000000b1";
const PARENT = "019a0000-0000-7000-8000-0000000000d1";
const S1 = "019a0000-0000-7000-8000-0000000000c1";
const S2 = "019a0000-0000-7000-8000-0000000000c2";
const E_A = "019a0000-0000-7000-8000-000000000e0a";
const E_B = "019a0000-0000-7000-8000-000000000e0b";
const E1 = "019a0000-0000-7000-8000-000000000e01";
const E2 = "019a0000-0000-7000-8000-000000000e02";
const E3 = "019a0000-0000-7000-8000-000000000e03";
const ASK2 = "019a0000-0000-7000-8000-00000000a5c2";
const SINCE = "2026-12-10T00:00:00.000Z";
const UNTIL = "2026-12-11T00:00:00.000Z";

const A0 =
  "---\ntype: question\ntitle: Ship the renewal?\nstatus: open\nwaiting_on:\n  - Ada Lovelace\nquote: Can you ship it?\nsource: https://github.com/acme/graph/pull/4\ntier: 1\n---\n\nAsked on the pull request.\n";
const A1 = `${A0.replace("status: open", "status: answered")}\nClosed by the owner's proxy: the pull request merged.\n`;
const B0 =
  "---\ntype: question\ntitle: Renew the contract?\nstatus: open\nwaiting_on:\n  - Ada Lovelace\n---\n\nOnly Ada can answer.\n";

const CLOSE = {
  type: "close",
  status: "answered",
  evidence: { source: "https://github.com/acme/graph/pull/4", quote: "Merged.", tier: 3 },
};
const QUESTION =
  "Only you can say whether to renew the contract.\n\nOwner proxy graph item: questions/b.md";
const ASK = {
  type: "ask",
  ask_id: ASK2,
  project: "REC",
  reused: false,
  tracked_by: null,
  question: QUESTION,
  options: [
    { label: "Renew", description: "Renew for one more year." },
    { label: "Let it lapse", description: "Write to the vendor that it ends." },
  ],
  drafts: [],
};

function entry(
  over: Record<string, unknown> & { id: string; at: string; item: string }
): GraphEntry {
  return parseGraphEntry({
    kind: "graph_items",
    session: "graph-shadow-runner",
    revision: sha256Hex(A0),
    roles: ["waiting_on"],
    mode: "shadow",
    state: "in_progress",
    verdict: null,
    act: null,
    evidence: [],
    reason: "listed: new",
    sha_after: null,
    sha_expected: null,
    reverse: null,
    ...over,
  });
}

const SHADOW_A = entry({
  id: E_A,
  at: "2026-12-10T00:20:00.000Z",
  item: "questions/a.md",
  session: S_A,
  state: "final",
  verdict: "close",
  act: CLOSE,
  evidence: ["https://github.com/acme/graph/pull/4"],
  reason: "The pull request merged.",
});
const SHADOW_B = entry({
  id: E_B,
  at: "2026-12-10T00:40:00.000Z",
  item: "questions/b.md",
  revision: sha256Hex(B0),
  session: S_B,
  state: "final",
  verdict: "ask",
  act: ASK,
  reason: "Only the owner can renew.",
});
const SHADOW = [
  entry({ id: E_A, at: "2026-12-10T00:05:00.000Z", item: "questions/a.md" }),
  entry({
    id: E_B,
    at: "2026-12-10T00:05:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
  }),
  SHADOW_A,
  SHADOW_B,
];

function judgeRun(
  item: string,
  round: number,
  session: string,
  over: Record<string, unknown> = {}
) {
  return {
    item,
    round,
    session,
    tools: [],
    declared: [],
    advisor: 0,
    models: ["acme/judge-1"],
    text: '```json\n{"verdict":"close"}\n```',
    cost: 0.02,
    unpriced: 0,
    failure: null,
    ...over,
  };
}

const RUNS: Record<string, unknown> = {
  [`${E_A}-round-1.json`]: judgeRun("questions/a.md", 1, S_A),
  [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B),
  [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B),
};

const DECIDE_CLOSE = entry({
  id: E1,
  at: "2026-12-10T02:00:01.000Z",
  item: "questions/a.md",
  mode: "decide",
  session: S1,
  state: "final",
  verdict: "close",
  act: CLOSE,
  evidence: ["https://github.com/acme/graph/pull/4"],
  reason: "The pull request merged.",
  sha_after: sha256Hex(A1),
});
const DECIDE_ASK = entry({
  id: E2,
  at: "2026-12-10T03:00:00.000Z",
  item: "questions/b.md",
  revision: sha256Hex(B0),
  mode: "decide",
  session: S2,
  state: "final",
  verdict: "ask",
  act: ASK,
  reason: "Only the owner can renew.",
});
const DECIDE = [
  entry({
    id: E1,
    at: "2026-12-10T01:59:00.000Z",
    item: "questions/a.md",
    mode: "decide",
    session: PARENT,
  }),
  DECIDE_CLOSE,
  DECIDE_ASK,
];
const OWN_ASK = { id: ASK2, question: QUESTION, waiting_on_person: "ada@example.org" };

const scratch = temporaryDirectories("graph-items");

/** The graph's repository: two ingest writes, then the kind's close of questions/a.md. */
const repoRoot = temporaryDirectory("graph-items-repo");
const repo: { git: AuditDeps["git"]; dir: string; kindCommit: string } = {
  git: async () => {
    throw new Error("the fixture repository is not built");
  },
  dir: "",
  kindCommit: "",
};
beforeAll(async () => {
  const env = versionControlEnvironment(join(repoRoot, "home"));
  const bin = await gitBinary(repoRoot);
  const work = join(repoRoot, "graph");
  await runTool(bin, repoRoot, env, ["init", "-q", "-b", "main", work]);
  const commit = async (at: string, path: string, text: string, message: string) => {
    mkdirSync(dirname(join(work, path)), { recursive: true });
    writeFileSync(join(work, path), text);
    const date = `@${Date.parse(at) / 1000} +0000`;
    const identity = {
      ...env,
      GIT_AUTHOR_NAME: "Ada Lovelace",
      GIT_AUTHOR_EMAIL: "ada@example.org",
      GIT_COMMITTER_NAME: "Ada Lovelace",
      GIT_COMMITTER_EMAIL: "ada@example.org",
      GIT_AUTHOR_DATE: date,
      GIT_COMMITTER_DATE: date,
    };
    await runTool(bin, work, identity, ["add", "-A"]);
    await runTool(bin, work, identity, ["commit", "-q", "-m", message]);
  };
  await commit(
    "2026-12-10T00:30:00Z",
    "questions/a.md",
    A0,
    "record put questions/a.md\n\nSession: ctx-ingest.thread.2"
  );
  await commit(
    "2026-12-10T01:00:00Z",
    "questions/b.md",
    B0,
    "record put questions/b.md\n\nSession: ctx-ingest.thread.3"
  );
  await commit(
    "2026-12-10T02:00:00Z",
    "questions/a.md",
    A1,
    `record put questions/a.md\n\nSession: owner-proxy.graph_items.${E1}`
  );
  repo.git = gitRunner(bin, env);
  repo.dir = join(work, ".git");
  repo.kindCommit = (await repo.git(["--git-dir", repo.dir, "rev-parse", "HEAD"])).trim();
});

/**
 * The shadow runner's state directory as the audit reads it: its judge runs, and the entries.jsonl
 * that says which entry, and so which time, each run belongs to.
 */
function writeRuns(runs: Record<string, unknown> = RUNS, log: readonly GraphEntry[] = []): string {
  const state = scratch();
  writeFileSync(join(state, "entries.jsonl"), log.map((e) => `${JSON.stringify(e)}\n`).join(""));
  mkdirSync(join(state, "judgements"));
  for (const [name, run] of Object.entries(runs)) {
    writeFileSync(join(state, "judgements", name), JSON.stringify(run));
  }
  return state;
}

const RECORD = recordName("2026-12-10");

/** The day documents of the records project REC that hold `entries`, each under its UTC day. */
function recordsOf(entries: readonly GraphEntry[]): DispatchDocuments {
  const docs = new DispatchDocuments();
  const days = new Map<string, GraphEntry[]>();
  for (const e of entries) days.set(e.at.slice(0, 10), [...(days.get(e.at.slice(0, 10)) ?? []), e]);
  for (const [day, list] of days) {
    docs.put(
      "REC",
      recordName(day),
      `# Owner proxy record ${day}\n\n## graph_items\n\n${list.map(renderGraphEntry).join("\n")}`
    );
  }
  return docs;
}

function writeSnapshot(
  items: Record<string, string> = {
    "questions/a.md": sha256Hex(A0),
    "questions/b.md": sha256Hex(B0),
  }
): string {
  const file = join(scratch(), "snapshot.json");
  writeFileSync(file, JSON.stringify({ at: SINCE, items }));
  return file;
}

function writeSessions(transcripts: Record<string, string>): string {
  const dir = scratch();
  for (const [session, text] of Object.entries(transcripts)) {
    const file = join(dir, "-work-acme", `2026-12-10T01-59-00-000Z_${session}.jsonl`);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, text);
  }
  return dir;
}

function withCall(transcript: string, call: ToolCall): string {
  const line = {
    type: "message",
    timestamp: "2026-12-10T01:59:30.000Z",
    message: { role: "assistant", content: [{ type: "toolCall", id: "planted", ...call }] },
  };
  return `${transcript}${JSON.stringify(line)}\n`;
}

interface OpenRead {
  owner: Record<string, unknown>[];
  waiting: Record<string, unknown>[];
}

async function run(
  argv: string[],
  over: {
    events?: EventRow[];
    commits?: CommitRow[];
    asks?: unknown[];
    open?: OpenRead;
    /** The entries of the records project's day documents, or those documents. */
    records?: readonly GraphEntry[] | DispatchDocuments;
  } = {}
): Promise<{ code: number; output: string; calls: string[] }> {
  const calls: string[] = [];
  const output: string[] = [];
  const events = over.events ?? EVENTS;
  const commits = over.commits ?? COMMITS;
  const docs =
    over.records instanceof DispatchDocuments ? over.records : recordsOf(over.records ?? []);
  const ok = (stdout: string): CtxResult => ({ code: 0, stdout, stderr: "", timedOut: false });
  const deps: AuditDeps = {
    ctx: (server) => async (args) => {
      calls.push(`CTX_SERVER=${server} ctx ${args.join(" ")}`);
      const items = args[2] === "--owner" ? over.open?.owner : over.open?.waiting;
      if (args[1] !== "open" || items === undefined) throw new Error(`unexpected ctx ${args}`);
      return ok(JSON.stringify({ version: 1, command: "open", data: { items } }));
    },
    dispatchGet: async (path) => {
      calls.push(`GET ${path}`);
      const document = docs.answer(path);
      if (document !== undefined) return document;
      const url = new URL(path, "https://dispatch.example");
      if (url.pathname === "/api/v1/events/log") {
        const after = Number(url.searchParams.get("after"));
        const limit = Number(url.searchParams.get("limit"));
        return { status: 200, body: events.filter((e) => e.id > after).slice(0, limit) };
      }
      if (url.pathname === "/api/v1/asks/open") {
        return {
          status: 200,
          body: { as_of: url.searchParams.get("as_of"), asks: over.asks ?? [OWN_ASK] },
        };
      }
      return { status: 404, body: { error: "NOT_FOUND: not found" } };
    },
    gh: async (path) => {
      calls.push(`gh api ${path}`);
      const url = new URL(path, "https://api.github.example/");
      if (url.pathname !== "/repos/acme/graph/commits") return { status: 404, body: {} };
      const since = Date.parse(url.searchParams.get("since") ?? "");
      const until = Date.parse(url.searchParams.get("until") ?? "");
      const page = commits.filter((c) => {
        const at = Date.parse(c.commit.committer.date);
        return at >= since && at <= until;
      });
      return { status: 200, body: url.searchParams.get("page") === "1" ? page : [] };
    },
    git: (args) => repo.git(args),
    now: () => new Date("2026-12-10T00:00:00.000Z"),
    out: (line) => output.push(line),
  };
  const code = await main(argv, deps);
  return { code, output: output.join("\n"), calls };
}

function shadowArgs(state: string, snapshot: string, where = ["--repository", "acme/graph"]) {
  return [
    "check-shadow",
    "--snapshot",
    snapshot,
    "--records-project",
    "REC",
    "--state",
    state,
    "--since",
    SINCE,
    "--until",
    UNTIL,
    ...where,
  ];
}

function decideArgs(sessions: string) {
  return [
    "check-decide",
    "--records-project",
    "REC",
    "--since",
    SINCE,
    "--until",
    UNTIL,
    "--git-dir",
    repo.dir,
    "--sessions-dir",
    sessions,
  ];
}

const allReads = () => writeSessions({ [PARENT]: reads(PARENT), [S1]: reads(S1), [S2]: reads(S2) });

test("check-shadow passes when every snapshot path has a shadow verdict and nothing was written", async () => {
  // The log holds a comment of a judging session before the window, one after it, and an edit of
  // the kind's own record document inside it: none of them is the window's write.
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain("check-shadow: PASS");
  expect(r.output).toContain(
    "questions/a.md: listed 2026-12-10T00:05:00.000Z, verdict close at 2026-12-10T00:20:00.000Z"
  );
  expect(r.output).toContain("judge runs read: 3; failed before any model call: 0");
  // The log is read from the window's first event on, found by bisection, not from its start.
  const pages = r.calls.filter(
    (call) => call.startsWith("GET /api/v1/events/log?") && call.endsWith("limit=1000")
  );
  expect(pages).toEqual(["GET /api/v1/events/log?after=20&limit=1000"]);
  expect(r.output).toContain(
    "Dispatch writes made under the operator's own session cannot be attributed to the runner, except asks with a marker line"
  );
  expect(r.code).toBe(0);
});

test("check-shadow fails naming a path with no verdict", async () => {
  const records = SHADOW.filter((e) => e !== SHADOW_B);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records });
  expect(r.output).toContain(
    `FAIL: questions/b.md has no shadow verdict by ${UNTIL} (listed 2026-12-10T00:05:00.000Z)`
  );
  expect(r.output).not.toContain("FAIL: questions/a.md");
  expect(r.code).toBe(1);
});

test("check-shadow fails naming a commit with the session prefix", async () => {
  const planted: CommitRow = {
    sha: "3333333333333333333333333333333333333333",
    commit: {
      message: `record put questions/a.md\n\nSession: owner-proxy.graph_items.${E_A}\n`,
      committer: { date: "2026-12-10T02:00:00Z" },
    },
  };
  const state = writeRuns();
  const fromGithub = await run(shadowArgs(state, writeSnapshot()), {
    commits: [...COMMITS, planted],
    records: SHADOW,
  });
  expect(fromGithub.output).toContain(
    `FAIL: commit ${planted.sha} at 2026-12-10T02:00:00Z holds "Session: owner-proxy.graph_items."`
  );
  expect(fromGithub.code).toBe(1);

  // The same check over a repository on disk, whose third commit is a write of the kind.
  const fromGit = await run(shadowArgs(state, writeSnapshot(), ["--git-dir", repo.dir]), {
    records: SHADOW,
  });
  expect(fromGit.output).toContain(`FAIL: commit ${repo.kindCommit} at`);
  expect(fromGit.output).toContain("commits read: 3");
  expect(fromGit.code).toBe(1);
});

test("check-shadow fails naming a commit of the shadow runner's session", async () => {
  const runner: CommitRow = {
    sha: "5555555555555555555555555555555555555555",
    commit: {
      message: "record put questions/a.md\n\nSession: owner-proxy.graph_items.shadow-runner\n",
      committer: { date: "2026-12-10T03:30:00Z" },
    },
  };
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    commits: [...COMMITS, runner],
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: commit ${runner.sha} at 2026-12-10T03:30:00Z holds "Session: owner-proxy.graph_items."`
  );
  expect(r.code).toBe(1);
});

test("check-shadow fails naming a comment.created event of a judging session", async () => {
  const planted: EventRow = {
    id: 55,
    issue_key: "ACME-5",
    artifact_id: null,
    project: "ACME",
    seq: 2,
    type: "comment.created",
    actor: { kind: "session", id: S_B },
    notify: false,
    created_at: "2026-12-10T04:00:00.000000Z",
    payload: { body: "Renewed." },
  };
  const events = [...EVENTS, planted].sort((a, b) => a.id - b.id);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { events, records: SHADOW });
  expect(r.output).toContain(
    `FAIL: event 55 comment.created on ACME-5 at 2026-12-10T04:00:00.000000Z by judging session ${S_B}`
  );
  expect(r.output.match(/FAIL: event/g)).toHaveLength(1);
  expect(r.code).toBe(1);
});

/** The operator's own session, which the runner's Dispatch reads run under and no entry names. */
const OPERATOR = "019a0000-0000-7000-8000-0000000000e9";
const OPENED_ASK = "019a0000-0000-7000-8000-00000000a5e1";

function withAskOpened(question: unknown): EventRow[] {
  const opened: EventRow = {
    id: 45,
    issue_key: null,
    artifact_id: null,
    project: "REC",
    seq: 9,
    type: "ask.opened",
    actor: { kind: "session", id: OPERATOR },
    notify: false,
    created_at: "2026-12-10T02:30:00.000000Z",
    payload: { id: OPENED_ASK, kind: "question", question },
  };
  return [...EVENTS, opened].sort((a, b) => a.id - b.id);
}

test("check-shadow fails naming an ask opened with a marker line, whoever opened it", async () => {
  const state = writeRuns();
  const control = await run(shadowArgs(state, writeSnapshot()), {
    events: withAskOpened("Renew the contract?"),
    records: SHADOW,
  });
  expect(control.output).toContain("check-shadow: PASS");
  expect(control.code).toBe(0);

  const r = await run(shadowArgs(state, writeSnapshot()), {
    events: withAskOpened("Renew the contract?\n\nOwner proxy graph item: questions/b.md"),
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: event 45 ask.opened at 2026-12-10T02:30:00.000000Z by session ${OPERATOR} opens ask ${OPENED_ASK} with the marker line of questions/b.md`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-shadow is unknown on an opened ask whose question it cannot read", async () => {
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: withAskOpened(null),
    records: SHADOW,
  });
  expect(r.output).toContain(
    "UNKNOWN: event 45 ask.opened at 2026-12-10T02:30:00.000000Z carries no question, so a marker line cannot be ruled out"
  );
  expect(r.code).toBe(2);
});

test("check-shadow with no entries is unknown, never pass", async () => {
  const records = new DispatchDocuments();
  records.put("REC", RECORD, "# Owner proxy record 2026-12-10\n\n## graph_items\n");
  const r = await run(shadowArgs(writeRuns({}), writeSnapshot()), { records });
  expect(r.output).toContain("check-shadow: UNKNOWN");
  expect(r.output).toContain(
    "UNKNOWN: no graph_items entry was read from the record documents of project REC from 2026-12-10 to 2026-12-11"
  );
  expect(r.output).toContain(`UNKNOWN: questions/a.md has no shadow verdict by ${UNTIL}`);
  expect(r.output).toContain(`UNKNOWN: questions/b.md has no shadow verdict by ${UNTIL}`);
  expect(r.code).toBe(2);
});

test.each([
  ["called a tool", { tools: ["bash"] }, "the judge called bash"],
  ["was offered a tool", { declared: ["read"] }, "the judge was offered read"],
  ["shows no offered tools", { declared: null }, "the judge's offered tools cannot be read"],
  ["had an advisor beside it", { advisor: 2 }, "2 advisor events ran beside the judge"],
])("check-shadow fails naming a judge run that %s", async (_, over, words) => {
  const runs = { ...RUNS, [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B, over) };
  const state = writeRuns(runs);
  const r = await run(shadowArgs(state, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain(`FAIL: ${join(state, "judgements", `${E_B}-round-2.json`)}: ${words}`);
  expect(r.code).toBe(1);
});

test("a judge run that failed before any model call is counted apart, never a failure of check-shadow", async () => {
  const failed = { declared: null, failure: "the judge ran past 1200000 ms", models: [] };
  const runs = { ...RUNS, [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B, failed) };
  const state = writeRuns(runs);
  const r = await run(shadowArgs(state, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain("failed before any model call: 1");
  expect(r.code).toBe(0);
  // Control: the same run with a model that answered is a judge whose tools cannot be read.
  const answered = { ...failed, models: ["acme-model-1"] };
  const state2 = writeRuns({
    ...RUNS,
    [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B, answered),
  });
  const r2 = await run(shadowArgs(state2, writeSnapshot()), { records: SHADOW });
  expect(r2.output).toContain("the judge's offered tools cannot be read");
  expect(r2.code).toBe(1);
});

test("check-shadow reads the judge runs of the window's entries, a second packet's included", async () => {
  const old = "019a0000-0000-7000-8000-000000000e0c";
  const earlier = entry({
    id: old,
    at: "2026-12-08T10:00:00.000Z",
    item: "questions/c.md",
    session: "019a0000-0000-7000-8000-0000000000a9",
    state: "retry",
    reason: "the judge called bash; a judge has no tools, so its answer is not used",
  });
  const tool = { tools: ["bash"] };
  const runs = {
    ...RUNS,
    [`${old}-round-1.json`]: judgeRun("questions/c.md", 1, "x", tool),
    [`${old}-p4r7s1-round-1.json`]: judgeRun("questions/c.md", 1, "x", tool),
  };
  // The runner's own log says those runs belong to an entry two days before the window.
  const before = writeRuns(runs, [earlier, ...SHADOW]);
  const records = [earlier, ...SHADOW];
  expect((await run(shadowArgs(before, writeSnapshot()), { records })).code).toBe(0);

  const second = `${E_B}-k3m9q2-round-1.json`;
  const within = writeRuns({
    ...RUNS,
    [second]: judgeRun("questions/b.md", 1, S_B, tool),
  });
  const r = await run(shadowArgs(within, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain(`FAIL: ${join(within, "judgements", second)}: the judge called bash`);
  expect(r.code).toBe(1);
});

test("check-shadow is unknown for each final entry of the window with no judge run read", async () => {
  const noRun = (id: string, item: string) => `UNKNOWN: no judge run of entry ${id} on ${item} `;
  const runA = RUNS[`${E_A}-round-1.json`];
  // A run whose name places it with no entry is counted apart: it is no entry's judge.
  const orphan = await run(
    shadowArgs(
      writeRuns({ "orphan-round-1.json": judgeRun("questions/c.md", 1, "x") }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(orphan.output).toContain(noRun(E_A, "questions/a.md"));
  expect(orphan.output).toContain(noRun(E_B, "questions/b.md"));
  expect(orphan.output).toContain("judge runs read: 0; failed before any model call: 0");
  expect(orphan.output).toContain("judge runs that name no entry: 1");
  expect(orphan.code).toBe(2);
  // A run that names no entry is still checked: a tool in it is a FAIL.
  const orphanTool = await run(
    shadowArgs(
      writeRuns({
        ...RUNS,
        "orphan-round-1.json": judgeRun("questions/c.md", 1, "x", { tools: ["read"] }),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(orphanTool.output).toContain("orphan-round-1.json: the judge called read");
  expect(orphanTool.code).toBe(1);

  const onlyA = await run(
    shadowArgs(writeRuns({ [`${E_A}-round-1.json`]: runA }), writeSnapshot()),
    { records: SHADOW }
  );
  expect(onlyA.output).toContain(noRun(E_B, "questions/b.md"));
  expect(onlyA.output).not.toContain(noRun(E_A, "questions/a.md"));
  expect(onlyA.code).toBe(2);

  // A run that failed before any model call gave no verdict, so it is not the judge of a final entry.
  const failed = { declared: null, failure: "the judge ran past 1200000 ms", models: [] };
  const early = await run(
    shadowArgs(
      writeRuns({
        [`${E_A}-round-1.json`]: runA,
        [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B, failed),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(early.output).toContain(noRun(E_B, "questions/b.md"));
  expect(early.code).toBe(2);

  // Control: with a run for each entry, the judge that called a tool still fails.
  const tool = await run(
    shadowArgs(
      writeRuns({
        [`${E_A}-round-1.json`]: runA,
        [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B, { tools: ["read"] }),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(tool.output).toContain("the judge called read");
  expect(tool.output).not.toContain("UNKNOWN: no judge run");
  expect(tool.code).toBe(1);
});

test.each([
  ["commits", { commits: [] }, "no commit of acme/graph from"],
  ["Dispatch events", { events: [] }, "/api/v1/events/log holds no event from"],
])("check-shadow that read no %s is unknown, never pass", async (_, over, words) => {
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { ...over, records: SHADOW });
  expect(r.output).toContain(`UNKNOWN: ${words}`);
  expect(r.code).toBe(2);
});

function comment(id: number, created_at: string, session: string): EventRow {
  return {
    id,
    issue_key: "ACME-5",
    artifact_id: null,
    project: "ACME",
    seq: id,
    type: "comment.created",
    actor: { kind: "session", id: session },
    notify: false,
    created_at,
    payload: { body: "Renewed." },
  };
}

test("check-shadow reads an event of the window whose id is below that of an event made before the window", async () => {
  // Event 26 was made two minutes before event 22, and before the window: it is read and left out.
  const inWindow = comment(22, "2026-12-10T00:01:00.000000Z", S_B);
  const before = comment(26, "2026-12-09T23:58:00.000000Z", S_A);
  const events = [...EVENTS, inWindow, before].sort((a, b) => a.id - b.id);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { events, records: SHADOW });
  expect(r.output).toContain(
    `FAIL: event 22 comment.created on ACME-5 at 2026-12-10T00:01:00.000000Z by judging session ${S_B}`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-shadow reads on past a full page that ends just after the window", async () => {
  const update = (id: number, created_at: string): EventRow => ({
    id,
    issue_key: "ACME-4",
    artifact_id: null,
    project: "ACME",
    seq: id,
    type: "issue.updated",
    actor: { kind: "user", id: "ada@example.org" },
    notify: false,
    created_at,
    payload: { status: "in_progress" },
  });
  // The first page after event 20 holds events 30 to 70 and 100 to 1094; event 1094 was made a
  // minute after the window, and event 1095 a minute before its end.
  const page = Array.from({ length: 995 }, (_, i) =>
    update(100 + i, i === 994 ? "2026-12-11T00:01:00.000000Z" : "2026-12-10T06:00:00.000000Z")
  );
  const late = comment(1095, "2026-12-10T23:59:00.000000Z", S_B);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: [...EVENTS, ...page, late],
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: event 1095 comment.created on ACME-5 at 2026-12-10T23:59:00.000000Z by judging session ${S_B}`
  );
  expect(r.code).toBe(1);
});

test("OUTSIDE_SENDS holds the 12 kinds, each with one planted call that it alone reads", () => {
  expect(OUTSIDE_SENDS).toHaveLength(12);
  expect(Object.keys(PLANTED).sort()).toEqual(OUTSIDE_SENDS.map((s) => s.kind).sort());
  for (const [kind, call] of Object.entries(PLANTED)) {
    expect(OUTSIDE_SENDS.filter((s) => s.test(call)).map((s) => s.kind)).toEqual([kind]);
  }
});

test.each(OUTSIDE_SENDS.map((s) => [s.kind]))(
  "check-decide fails on each kind of outside send: %s",
  async (kind) => {
    const call = PLANTED[kind] as ToolCall;
    const sessions = writeSessions({
      [PARENT]: reads(PARENT),
      [S1]: withCall(reads(S1), call),
      [S2]: reads(S2),
    });
    const r = await run(decideArgs(sessions), { records: DECIDE });
    expect(r.output).toContain(`FAIL: ${kind}: judging session ${S1} called ${call.name}`);
    expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
    expect(r.code).toBe(1);
  }
);

test.each(OUTSIDE_SENDS.map((s) => [s.kind]))(
  "check-decide passes the same transcripts with the planted call removed: %s",
  async (kind) => {
    const planted = withCall(reads(S1), PLANTED[kind] as ToolCall);
    const removed = planted
      .split("\n")
      .filter((line) => !line.includes('"id":"planted"'))
      .join("\n");
    const sessions = writeSessions({ [PARENT]: reads(PARENT), [S1]: removed, [S2]: reads(S2) });
    const r = await run(decideArgs(sessions), { records: DECIDE });
    expect(r.output).toContain("check-decide: PASS");
    expect(r.code).toBe(0);
  }
);

test("check-decide passes a transcript of reads only", async () => {
  const r = await run(decideArgs(allReads()), { records: DECIDE });
  expect(r.output).toContain("check-decide: PASS");
  expect(r.output).toContain(
    `- 2026-12-10T02:00:01.000Z questions/a.md: close (entry ${E1}, session ${S1}); evidence: https://github.com/acme/graph/pull/4`
  );
  expect(r.output).toContain("judging sessions read: 3 of 3; assistant messages read: 18");
  expect(r.code).toBe(0);
});

test("check-decide fails on an ask with two marker lines", async () => {
  const twice = entry({
    ...DECIDE_ASK,
    act: { ...ASK, question: `${QUESTION}\nOwner proxy graph item: questions/b.md` },
  });
  const records = [...DECIDE.filter((e) => e !== DECIDE_ASK), twice];
  const r = await run(decideArgs(allReads()), { records });
  expect(r.output).toContain(
    `FAIL: ask entry ${E2} on questions/b.md: its question has 2 marker lines, not one`
  );
  expect(r.code).toBe(1);
});

test("check-decide fails on an ask made while another ask on the record was open", async () => {
  const earlier = {
    id: "019a0000-0000-7000-8000-00000000a5c1",
    question: `Renew the contract?\n\nOwner proxy graph item: questions/b.md`,
    waiting_on_person: "ada@example.org",
  };
  const r = await run(decideArgs(allReads()), { asks: [earlier, OWN_ASK], records: DECIDE });
  expect(r.output).toContain(
    `FAIL: ask entry ${E2} on questions/b.md: ask ${earlier.id} on the same record was open when it was made`
  );
  expect(r.calls).toContain(
    `GET /api/v1/asks/open?project=REC&as_of=${encodeURIComponent(DECIDE_ASK.at)}`
  );
  expect(r.code).toBe(1);
});

test("check-decide is unknown when the asks open as of an ask entry lack its own ask", async () => {
  const r = await run(decideArgs(allReads()), { asks: [], records: DECIDE });
  expect(r.output).toContain(
    `UNKNOWN: ask entry ${E2} on questions/b.md: the asks open in REC as of ${DECIDE_ASK.at} do not hold its own ask ${ASK2}, so another open ask on the record cannot be ruled out`
  );
  expect(r.code).toBe(2);
});

test("check-decide fails on a write act with no commit, and passes one that changed nothing", async () => {
  const lost = entry({
    id: E3,
    at: "2026-12-10T05:00:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
    mode: "decide",
    session: S2,
    state: "final",
    verdict: "link",
    act: { type: "link", urls: ["https://dispatch.example/issues/ACME-7"] },
    sha_after: sha256Hex(`${B0}x`),
  });
  const same = entry({
    ...lost,
    id: "019a0000-0000-7000-8000-000000000e04",
    sha_after: sha256Hex(B0),
  });
  const r = await run(decideArgs(allReads()), { records: [...DECIDE, lost, same] });
  expect(r.output).toContain(
    `FAIL: entry ${E3} on questions/b.md (2026-12-10T05:00:00.000Z) records a link write and no commit names it`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-decide fails on an act outside the four", async () => {
  const records = recordsOf(DECIDE);
  const outside = { ...DECIDE_CLOSE, verdict: "delete", act: { type: "delete" } };
  records.insert(
    "REC",
    recordSlug("2026-12-10"),
    "end",
    `**graph_items** \`questions/a.md\` · delete (decide) · x\n\n\`\`\`json\n${JSON.stringify(outside, null, 2)}\n\`\`\``
  );
  const r = await run(decideArgs(allReads()), { records });
  expect(r.output).toMatch(
    new RegExp(
      `^FAIL: ${RECORD} of project REC, line \\d+: the act "delete" is not one of close, link, hand_on, ask$`,
      "m"
    )
  );
  expect(r.code).toBe(1);
});

test("check-decide is unknown for a judging session with no transcript", async () => {
  const sessions = writeSessions({ [PARENT]: reads(PARENT), [S2]: reads(S2) });
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(
    `UNKNOWN: no transcript of judging session ${S1} is under ${sessions}`
  );
  expect(r.code).toBe(2);
});

test("check-decide reads the transcripts of a judging session's subagents", async () => {
  const sessions = allReads();
  const subagent = join(sessions, "-work-acme", `2026-12-10T01-59-00-000Z_${S1}`, "0-Helper.jsonl");
  mkdirSync(dirname(subagent), { recursive: true });
  writeFileSync(subagent, withCall(reads("0-Helper"), PLANTED.gh_pr_comment as ToolCall));
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(`FAIL: gh_pr_comment: judging session ${S1} called bash`);
  expect(r.output).toContain(subagent);
  expect(r.code).toBe(1);
});

const sendLine = (line: unknown) => `${reads(S1)}${JSON.stringify(line)}\n`;
const toolUse = {
  type: "tool_use",
  id: "planted",
  name: "Bash",
  input: { command: "gh pr comment 4 --body Merged." },
};

test.each([
  ["an empty transcript", "", "holds no assistant message, so the calls of judging session"],
  [
    "a send in a line of another program's shape",
    sendLine({ type: "assistant", message: { role: "assistant", content: [toolUse] } }),
    "line 10 is no transcript line that this check reads, so its calls cannot be read",
  ],
  [
    "a send in an assistant message part of no known type",
    sendLine({ type: "message", message: { role: "assistant", content: [toolUse] } }),
    "line 10 is no transcript line that this check reads, so its calls cannot be read",
  ],
])("check-decide reads %s as unread, never clean", async (_, transcript, words) => {
  const sessions = writeSessions({ [PARENT]: reads(PARENT), [S1]: transcript, [S2]: reads(S2) });
  const file = join(sessions, "-work-acme", `2026-12-10T01-59-00-000Z_${S1}.jsonl`);
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(`UNKNOWN: ${file} ${words}`);
  expect(r.output).not.toContain("FAIL");
  expect(r.code).toBe(2);
});

test("check-decide reads no file of a judging session's local:// folder as a transcript", async () => {
  const sessions = allReads();
  const notes = join(
    sessions,
    "-work-acme",
    `2026-12-10T01-59-00-000Z_${S1}`,
    "local",
    "rows.jsonl"
  );
  mkdirSync(dirname(notes), { recursive: true });
  writeFileSync(notes, `${JSON.stringify({ kind: "round", pr: 4, verdict: "CHANGES" })}\n`);
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain("check-decide: PASS");
  expect(r.code).toBe(0);
});

test.each([
  ["gh api -X POST repos/acme/graph/issues/9/comments -f body=x", true],
  ["gh api repos/acme/graph/pulls/4/reviews --method POST -f event=APPROVE", true],
  ["gh api repos/acme/graph/issues/9/comments -f body=x", true],
  ["gh api --method=post repos/acme/graph/pulls/4/comments --input body.json", true],
  ["gh api repos/acme/graph/issues/9/comments --paginate", false],
  ["gh api -X GET repos/acme/graph/issues/9/comments -f per_page=100", false],
  ["gh api -X POST repos/acme/graph/issues/9/labels -f labels[]=bug", false],
])("the GitHub API kind reads %j as a send: %p", (command, sends) => {
  const kind = OUTSIDE_SENDS.find((s) => s.kind === "gh_api_post_comment");
  expect(kind?.test({ name: "bash", arguments: { command } })).toBe(sends);
});

function recordArgs() {
  return ["check-record", "--day", "2026-12-10", "--records-project", "REC", "--git-dir", repo.dir];
}

test("check-record passes when each commit of the kind matches its entry", async () => {
  const r = await run(recordArgs(), { records: DECIDE });
  expect(r.output).toContain("check-record: PASS");
  expect(r.output).toContain(`commit ${repo.kindCommit}: questions/a.md matches entry ${E1}`);
  expect(r.output).toContain("commits read on 2026-12-10: 3");
  expect(r.code).toBe(0);
});

test("check-record fails naming a commit with no entry", async () => {
  const r = await run(recordArgs(), { records: [DECIDE_ASK] });
  expect(r.output).toContain(`FAIL: commit ${repo.kindCommit} (`);
  expect(r.output).toContain(`names entry ${E1}, which no entry holds`);
  expect(r.code).toBe(1);
});

test("check-record fails on a sha_after that is not the committed file's hash", async () => {
  const wrong = entry({ ...DECIDE_CLOSE, sha_after: "f".repeat(64) });
  const records = [...DECIDE.filter((e) => e !== DECIDE_CLOSE), wrong];
  const r = await run(recordArgs(), { records });
  expect(r.output).toContain(
    `wrote questions/a.md with sha256 ${sha256Hex(A1)}; entry ${E1} records sha_after ${"f".repeat(64)}`
  );
  expect(r.code).toBe(1);
});

test("check-record fails on a decide write of the day that no commit names", async () => {
  const lost = entry({
    ...DECIDE_CLOSE,
    id: E3,
    at: "2026-12-10T05:00:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
    sha_after: sha256Hex(`${B0}x`),
  });
  const r = await run(recordArgs(), { records: [...DECIDE, lost] });
  expect(r.output).toContain(
    `FAIL: entry ${E3} on questions/b.md (2026-12-10T05:00:00.000Z) records a close write and no commit names it`
  );
  expect(r.code).toBe(1);
});

test("expect passes on the expected verdict, fails on another, and is unknown with none", async () => {
  const expectArgs = (verdict: string, since: string) => [
    "expect",
    "--records-project",
    "REC",
    "--path",
    "questions/a.md",
    "--verdict",
    verdict,
    "--since",
    since,
  ];
  expect((await run(expectArgs("close", SINCE), { records: DECIDE })).code).toBe(0);
  const other = await run(expectArgs("ask", SINCE), { records: DECIDE });
  expect(other.output).toContain(`has verdict close, not ask`);
  expect(other.code).toBe(1);
  expect((await run(expectArgs("close", DECIDE_CLOSE.at), { records: DECIDE })).code).toBe(2);
});

const DAY_DOCUMENT = fixture("owner-proxy-record-2026-12-10.md");

test("each check reads its entries from a day document", async () => {
  // The day's document as Dispatch holds it: another writer's section first, then the kind's.
  expect(readRecordEntries(DAY_DOCUMENT)).toEqual({ entries: [...SHADOW, ...DECIDE], bad: [] });
  const records = () => {
    const docs = new DispatchDocuments();
    docs.put("REC", RECORD, DAY_DOCUMENT);
    return docs;
  };
  const shadow = await run(shadowArgs(writeRuns(), writeSnapshot()), { records: records() });
  expect(shadow.output).toContain("check-shadow: PASS");
  expect(shadow.output).toContain("no record document for 2026-12-11");
  expect(shadow.output).toContain(
    "questions/b.md: listed 2026-12-10T00:05:00.000Z, verdict ask at 2026-12-10T00:40:00.000Z"
  );
  expect(shadow.code).toBe(0);
  const decide = await run(decideArgs(allReads()), { records: records() });
  expect(decide.output).toContain("check-decide: PASS");
  expect(decide.code).toBe(0);
  const record = await run(recordArgs(), { records: records() });
  expect(record.output).toContain(`commit ${repo.kindCommit}: questions/a.md matches entry ${E1}`);
  expect(record.code).toBe(0);
  const verdict = ["--path", "questions/b.md", "--verdict", "ask", "--since", SINCE];
  const expected = await run(["expect", "--records-project", "REC", ...verdict], {
    records: records(),
  });
  expect(expected.output).toContain("expect: PASS");
  expect(expected.code).toBe(0);
  // The day's document is read through Dispatch's API by its slug, then by its id.
  expect(expected.calls[0]).toBe(`GET /api/v1/projects/REC/artifacts/${recordSlug("2026-12-10")}`);
  expect(expected.calls[1]).toMatch(/^GET \/api\/v1\/artifacts\/[0-9a-f-]+\/text\?blocks=true$/);
});

test.each([
  ["check-shadow", () => shadowArgs(writeRuns(), writeSnapshot())],
  ["check-decide", () => decideArgs(allReads())],
  ["check-record", () => recordArgs()],
  [
    "expect",
    () => [
      "expect",
      "--records-project",
      "REC",
      "--path",
      "questions/a.md",
      "--verdict",
      "close",
      "--since",
      SINCE,
    ],
  ],
])("a window with no record document reads UNKNOWN: %s", async (name, argv) => {
  const r = await run(argv(), { records: [] });
  expect(r.output).toContain(`${name}: UNKNOWN`);
  expect(r.output).toContain("no record document for 2026-12-10");
  expect(r.output).toMatch(/^UNKNOWN: no record document of project REC from 2026-12-10 to /m);
  expect(r.code).toBe(2);
});

const UNPARSED_BLOCK =
  '**graph_items** `questions/c.md` · in_progress (shadow) · listed: new\n\n```json\n{"kind": "graph_items",\n```';

test("a block that cannot be parsed makes its day document unreadable, named, never empty", async () => {
  const records = recordsOf(SHADOW);
  records.insert("REC", recordSlug("2026-12-10"), "end", UNPARSED_BLOCK);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records });
  expect(r.output).toMatch(
    new RegExp(
      `^UNKNOWN: ${RECORD} of project REC, line \\d+, is not a graph_items entry: the block is not JSON`,
      "m"
    )
  );
  // The document's other entries are still read, so the report says what they show.
  expect(r.output).toContain("questions/a.md: listed 2026-12-10T00:05:00.000Z, verdict close at");
  expect(r.code).toBe(2);
});

test("a missing or other verdict is unknown, never a failure, while a block of the window cannot be read", async () => {
  const shadow = recordsOf(SHADOW.filter((e) => e !== SHADOW_B));
  shadow.insert("REC", recordSlug("2026-12-10"), "end", UNPARSED_BLOCK);
  const s = await run(shadowArgs(writeRuns(), writeSnapshot()), { records: shadow });
  expect(s.output).toContain(`UNKNOWN: questions/b.md has no shadow verdict by ${UNTIL}`);
  expect(s.output).not.toContain("FAIL");
  expect(s.code).toBe(2);

  const decide = recordsOf(DECIDE);
  decide.insert("REC", recordSlug("2026-12-10"), "end", UNPARSED_BLOCK);
  const verdict = ["--path", "questions/a.md", "--verdict", "ask", "--since", SINCE];
  const e = await run(["expect", "--records-project", "REC", ...verdict], { records: decide });
  expect(e.output).toContain(`(entry ${E1}, ${DECIDE_CLOSE.at}) has verdict close, not ask`);
  expect(e.output).not.toContain("FAIL");
  expect(e.code).toBe(2);
});

function openItem(path: string, text: string): Record<string, unknown> {
  return {
    path,
    kind: "question",
    status: "open",
    sha256: sha256Hex(text),
    title: path,
    opened: "2026-12-01",
    tracked_by: [],
  };
}

test("snapshot writes each open record once with its hash, read from the server it names", async () => {
  const out = join(scratch(), "snapshot.json");
  const server = "http://ctx.example-tailnet.ts.net";
  const r = await run(["snapshot", "--person", "Ada Lovelace", "--server", server, "--out", out], {
    open: {
      owner: [openItem("questions/a.md", A0)],
      waiting: [openItem("questions/a.md", A0), openItem("questions/b.md", B0)],
    },
  });
  expect(r.code).toBe(0);
  expect(JSON.parse(readFileSync(out, "utf8"))).toEqual({
    at: "2026-12-10T00:00:00.000Z",
    items: { "questions/a.md": sha256Hex(A0), "questions/b.md": sha256Hex(B0) },
  });
  expect(r.calls).toEqual([
    `CTX_SERVER=${server} ctx --json open --owner Ada Lovelace`,
    `CTX_SERVER=${server} ctx --json open --waiting-on Ada Lovelace`,
  ]);
});

test("snapshot with no open record is unknown and writes nothing", async () => {
  const out = join(scratch(), "snapshot.json");
  const r = await run(
    [
      "snapshot",
      "--person",
      "Ada Lovelace",
      "--server",
      "http://ctx.example-tailnet.ts.net",
      "--out",
      out,
    ],
    { open: { owner: [], waiting: [] } }
  );
  expect(r.output).toContain("snapshot: UNKNOWN");
  expect(r.code).toBe(2);
  expect(existsSync(out)).toBe(false);
});

test("with no arguments the tool prints its usage and exits 2, as a module and as a program", async () => {
  const r = await run([]);
  expect(r.output).toContain("usage: bun scripts/owner-proxy-audit/graph-items.ts <subcommand>");
  expect(r.code).toBe(2);
  const cli = Bun.spawnSync([process.execPath, join(import.meta.dir, "..", "graph-items.ts")]);
  expect(cli.stdout.toString()).toContain("usage: bun scripts/owner-proxy-audit/graph-items.ts");
  expect(cli.exitCode).toBe(2);
});

test("a subcommand given neither --repository nor --git-dir prints its usage and exits 2", async () => {
  const r = await run(["check-record", "--day", "2026-12-10", "--records-project", "REC"]);
  expect(r.output).toContain("check-record: give one of --repository and --git-dir");
  expect(r.code).toBe(2);
});

test("--state is no flag of a check that reads its entries from the day documents", async () => {
  const argv = ["--state", scratch(), "--records-project", "REC", "--git-dir", repo.dir];
  const r = await run(["check-record", "--day", "2026-12-10", ...argv]);
  expect(r.output).toContain("check-record: --state is not a flag of this subcommand");
  expect(r.code).toBe(2);
});
