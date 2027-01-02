// The graph_items audit's fixtures, which its test files share: the entries, judge runs, wakes,
// events, commits and transcripts of one day, and `auditHarness`, which a test file calls at its
// module scope for the scratch directories, the graph repository and the run of `main` over them.
import { beforeAll } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { recordName } from "../../../../skills/owner-proxy/scripts/lib/record-doc.ts";
import { DispatchDocuments } from "../../../owner-proxy/__tests__/fixtures/dispatch-documents.ts";
import type { CtxResult } from "../../../owner-proxy/graph/ctx.ts";
import {
  type GraphEntry,
  parseGraphEntry,
  renderGraphEntry,
} from "../../../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../../../owner-proxy/graph/frontmatter.ts";
import { gitRunner } from "../../commits.ts";
import { type AuditDeps, main } from "../../graph-items.ts";
import type { ToolCall } from "../../transcripts.ts";

const FIXTURES = join(import.meta.dir, "graph-items");
export const fixture = (name: string) => readFileSync(join(FIXTURES, name), "utf8");

export interface EventRow {
  id: number;
  created_at: string;
  [key: string]: unknown;
}
export interface CommitRow {
  sha: string;
  commit: { message: string; committer: { date: string } };
}

export const EVENTS: EventRow[] = JSON.parse(fixture("events.json"));
export const COMMITS: CommitRow[] = JSON.parse(fixture("commits.json"));
export const PLANTED: Record<string, ToolCall> = JSON.parse(fixture("outside-sends.json"));
export const reads = (session: string) =>
  fixture("reads-only.jsonl").replaceAll("SESSION_ID", session);

/** Judging sessions in shadow, and the sessions of decide: a parent and its two judges. */
export const S_A = "019a0000-0000-7000-8000-0000000000a1";
export const S_B = "019a0000-0000-7000-8000-0000000000b1";
export const PARENT = "019a0000-0000-7000-8000-0000000000d1";
export const S1 = "019a0000-0000-7000-8000-0000000000c1";
export const S2 = "019a0000-0000-7000-8000-0000000000c2";
/** The session a wake's Dispatch writes are made as, which its wake records name. */
export const WAKE_SESSION = "019a0000-0000-7000-8000-0000000000e1";
export const E_A = "019a0000-0000-7000-8000-000000000e0a";
export const E_B = "019a0000-0000-7000-8000-000000000e0b";
export const E1 = "019a0000-0000-7000-8000-000000000e01";
export const E2 = "019a0000-0000-7000-8000-000000000e02";
export const E3 = "019a0000-0000-7000-8000-000000000e03";
export const ASK2 = "019a0000-0000-7000-8000-00000000a5c2";
export const SINCE = "2026-12-10T00:00:00.000Z";
export const UNTIL = "2026-12-11T00:00:00.000Z";

export const A0 =
  "---\ntype: question\ntitle: Ship the renewal?\nstatus: open\nwaiting_on:\n  - Ada Lovelace\nquote: Can you ship it?\nsource: https://github.com/acme/graph/pull/4\ntier: 1\n---\n\nAsked on the pull request.\n";
export const A1 = `${A0.replace("status: open", "status: answered")}\nClosed by the owner's proxy: the pull request merged.\n`;
export const B0 =
  "---\ntype: question\ntitle: Renew the contract?\nstatus: open\nwaiting_on:\n  - Ada Lovelace\n---\n\nOnly Ada can answer.\n";

const CLOSE = {
  type: "close",
  status: "answered",
  evidence: { source: "https://github.com/acme/graph/pull/4", quote: "Merged.", tier: 3 },
};
export const QUESTION =
  "Only you can say whether to renew the contract.\n\nOwner proxy graph item: questions/b.md";
export const ASK = {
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

export function entry(
  over: Record<string, unknown> & { id: string; at: string; item: string }
): GraphEntry {
  return parseGraphEntry({
    kind: "graph_items",
    session: WAKE_SESSION,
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
export const SHADOW_B = entry({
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
export const SHADOW = [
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

export function judgeRun(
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

export const RUNS: Record<string, unknown> = {
  [`${E_A}-round-1.json`]: judgeRun("questions/a.md", 1, S_A),
  [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B),
  [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B),
};

/** A readable wake record, naming the Dispatch actor the wake wrote as. */
export function wake(at: string, over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    at,
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: ["questions/a.md", "questions/b.md"],
    items: 2,
    listed: ["questions/a.md", "questions/b.md"],
    running: 0,
    waiting: 0,
    dispatch_actor: { kind: "session", id: WAKE_SESSION },
    ...over,
  };
}

/** The wake that began just before the window and judged its records. */
const WAKES: readonly unknown[] = [wake("2026-12-09T23:55:00.000Z")];

export const DECIDE_CLOSE = entry({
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
export const DECIDE_ASK = entry({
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
export const DECIDE = [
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
export const OWN_ASK = { id: ASK2, question: QUESTION, waiting_on_person: "ada@example.org" };

export const RECORD = recordName("2026-12-10");

/** The day documents of the records project REC that hold `entries`, each under its UTC day. */
export function recordsOf(entries: readonly GraphEntry[]): DispatchDocuments {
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

/** A block of the kind in a day document whose JSON is cut off. */
export const UNPARSED_BLOCK =
  '**graph_items** `questions/c.md` · in_progress (shadow) · listed: new\n\n```json\n{"kind": "graph_items",\n```';

export function withCall(transcript: string, call: ToolCall): string {
  const line = {
    type: "message",
    timestamp: "2026-12-10T01:59:30.000Z",
    message: { role: "assistant", content: [{ type: "toolCall", id: "planted", ...call }] },
  };
  return `${transcript}${JSON.stringify(line)}\n`;
}

/** A comment on ACME-5 made by the session `session`. */
export function comment(id: number, created_at: string, session: string): EventRow {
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

export function shadowArgs(
  state: string,
  snapshot: string,
  where = ["--repository", "acme/graph"]
) {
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

interface OpenRead {
  owner: Record<string, unknown>[];
  waiting: Record<string, unknown>[];
}

interface AskPage {
  items: unknown[];
  total: number;
  limit: number;
  offset: number;
  count: number;
  waiting_on_human: number;
  waiting_on_agent: number;
  as_of: string;
}

export interface RunOver {
  events?: EventRow[];
  commits?: CommitRow[];
  asks?: unknown[];
  askPage?: (page: AskPage) => { status: number; body: unknown };
  open?: OpenRead;
  /** The entries of the records project's day documents, or those documents. */
  records?: readonly GraphEntry[] | DispatchDocuments;
}

/**
 * Registers the file's scratch directories and, unless `repository` is false, the graph
 * repository it builds before its first row, and returns what reads them. Call it once at a test
 * file's module scope: its hooks land in the scope of the call.
 */
export function auditHarness({ repository = true }: { repository?: boolean } = {}) {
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
    if (!repository) return;
    const env = versionControlEnvironment(join(repoRoot, "home"));
    const bin = await gitBinary(repoRoot);
    const work = join(repoRoot, "graph");
    await runTool(bin, repoRoot, env, ["init", "-q", "-b", "main", work]);
    const commits = [
      [
        "2026-12-10T00:30:00Z",
        "questions/a.md",
        A0,
        "record put questions/a.md\n\nSession: ctx-ingest.thread.2",
      ],
      [
        "2026-12-10T01:00:00Z",
        "questions/b.md",
        B0,
        "record put questions/b.md\n\nSession: ctx-ingest.thread.3",
      ],
      [
        "2026-12-10T02:00:00Z",
        "questions/a.md",
        A1,
        `record put questions/a.md\n\nSession: owner-proxy.graph_items.${E1}`,
      ],
    ] as const;
    const fastImportData = (text: string) => `data ${Buffer.byteLength(text)}\n${text}\n`;
    const stream = commits
      .map(([at, path, text, message], index) => {
        const identity = `Ada Lovelace <ada@example.org> ${Date.parse(at) / 1000} +0000`;
        return (
          `commit refs/heads/main\nmark :${index + 1}\n` +
          `author ${identity}\ncommitter ${identity}\n${fastImportData(`${message}\n`)}` +
          `M 100644 inline ${path}\n${fastImportData(text)}\n`
        );
      })
      .join("");
    const marks = join(repoRoot, "marks");
    const imported = Bun.spawn([bin, "fast-import", "--quiet", `--export-marks=${marks}`], {
      cwd: work,
      env,
      stdin: Buffer.from(stream),
      stdout: "ignore",
      stderr: "pipe",
    });
    const [code, stderr] = await Promise.all([
      imported.exited,
      new Response(imported.stderr).text(),
    ]);
    if (code !== 0) throw new Error(`git fast-import exited ${code}: ${stderr.trim()}`);
    const finalMark = `:${commits.length} `;
    const kindCommit = readFileSync(marks, "utf8")
      .split("\n")
      .find((line) => line.startsWith(finalMark))
      ?.slice(finalMark.length);
    if (!kindCommit) throw new Error(`git fast-import did not export mark ${finalMark.trim()}`);
    repo.git = gitRunner(bin, env);
    repo.dir = join(work, ".git");
    repo.kindCommit = kindCommit;
  });

  /**
   * The state directory of the judge runs as the audit reads it: its judge runs, the entries.jsonl
   * that says which entry, and so which time, each run belongs to, and the wakes.jsonl whose
   * records name the Dispatch actor each wake wrote as (a text is written as the line it is).
   */
  function writeRuns(
    runs: Record<string, unknown> = RUNS,
    log: readonly GraphEntry[] = [],
    wakes: readonly unknown[] = WAKES
  ): string {
    const state = scratch();
    writeFileSync(join(state, "entries.jsonl"), log.map((e) => `${JSON.stringify(e)}\n`).join(""));
    writeFileSync(
      join(state, "wakes.jsonl"),
      wakes.map((w) => `${typeof w === "string" ? w : JSON.stringify(w)}\n`).join("")
    );
    mkdirSync(join(state, "judgements"));
    for (const [name, run] of Object.entries(runs)) {
      writeFileSync(join(state, "judgements", name), JSON.stringify(run));
    }
    return state;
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

  async function run(
    argv: string[],
    over: RunOver = {}
  ): Promise<{ code: number; output: string; calls: string[] }> {
    const calls: string[] = [];
    const output: string[] = [];
    const events = over.events ?? EVENTS;
    const commits = over.commits ?? COMMITS;
    const asks = over.asks ?? [OWN_ASK];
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
        if (url.pathname === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          const limit = Number(url.searchParams.get("limit"));
          const sort = url.searchParams.get("sort");
          if (sort !== "id" && sort !== "-id") throw new Error(`unexpected event sort ${sort}`);
          const rows = events.filter((e) => e.id > after);
          if (sort === "-id") rows.reverse();
          const page = rows.slice(0, limit);
          return {
            status: 200,
            body: { items: page.length === 0 ? null : page, limit, offset: 0, total: null },
          };
        }
        const query = url.searchParams;
        const asOf = query.get("as_of");
        const offset = query.get("offset");
        if (
          url.pathname === "/api/v2/asks" &&
          query.get("project") === "REC" &&
          query.get("state") === "open" &&
          query.get("sort") === "created_at" &&
          query.get("limit") === "200" &&
          offset !== null &&
          /^(0|[1-9]\d*)$/.test(offset) &&
          asOf !== null &&
          Number.isFinite(Date.parse(asOf))
        ) {
          const start = Number(offset);
          const page: AskPage = {
            items: asks.slice(start, start + 200),
            total: asks.length,
            limit: 200,
            offset: start,
            count: asks.length,
            waiting_on_human: asks.length,
            waiting_on_agent: 0,
            as_of: asOf.replace(/\.000Z$/, "Z"),
          };
          return over.askPage?.(page) ?? { status: 200, body: page };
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

  function recordArgs() {
    return [
      "check-record",
      "--day",
      "2026-12-10",
      "--records-project",
      "REC",
      "--git-dir",
      repo.dir,
    ];
  }

  const allReads = () =>
    writeSessions({ [PARENT]: reads(PARENT), [S1]: reads(S1), [S2]: reads(S2) });

  return {
    scratch,
    repo,
    writeRuns,
    writeSnapshot,
    writeSessions,
    run,
    decideArgs,
    recordArgs,
    allReads,
  };
}
