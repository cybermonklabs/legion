import { afterEach, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import type { GhGet } from "../../owner-proxy/graph/coverage.ts";
import type { CtxResult, RunCtx } from "../../owner-proxy/graph/ctx.ts";
import type { GraphEntry, GraphVerdict } from "../../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import { JUDGE_PROFILE, judgeCommand, readJudgeStream } from "../../owner-proxy/graph/judge.ts";
import type { OutcomeEvent, RecordVersion } from "../../owner-proxy/graph/outcome.ts";
import type { DispatchGet } from "../../owner-proxy/graph/source.ts";
import {
  type AgreementDeps,
  buildPacket,
  caseJudgeRequest,
  clopperPearsonLower,
  DEFAULT_CONFIDENCE,
  drawCases,
  type JudgeAnswer,
  judgeAnswerOf,
  main,
  type PacketDeps,
  packetViolations,
  scoreBacktest,
} from "../graph-agreement.ts";

const directories = temporaryDirectories("graph-agreement");
const FIXTURE = join(import.meta.dir, "fixtures", "graph-agreement", "omp-json-no-tools.jsonl");
const SCRIPT = join(import.meta.dir, "..", "graph-agreement.ts");

const T0 = "2026-11-10T00:00:00Z";
const CUT = "2026-11-10T23:59:59Z";
const LATER = "2026-11-11T00:00:00Z";
const T2 = "2026-11-12T00:00:00Z";
const SERVER = "http://ctx.example-tailnet.ts.net";

const savedEnv = { ...process.env };
afterEach(() => {
  for (const name of ["DISPATCH_TOKEN", "GH_TOKEN"]) {
    if (savedEnv[name] === undefined) delete process.env[name];
    else process.env[name] = savedEnv[name];
  }
});

interface Fields {
  status: string;
  sources: string[];
  tracked_by?: string[];
  body?: string;
}

function recordText(fields: Fields): string {
  const lines = [
    "---",
    "type: question",
    'title: "Does Ada Lovelace review acme/graph#4?"',
    `status: ${fields.status}`,
    "owner: unassigned",
    "waiting_on:",
    '  - "Ada Lovelace"',
  ];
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
  lines.push("---", "", fields.body ?? "Body.", "");
  return lines.join("\n");
}

function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

function resolved(text: string): CtxResult {
  return ok(
    JSON.stringify({
      version: 1,
      command: "resolve",
      data: { results: [{ pointer: "p", text, error: null }] },
    })
  );
}

/** A thread of three messages: two before the cut, the third after it. */
const THREAD = [
  "[2026-11-10T01:00:00+00:00] Grace Hopper [top-level]",
  "Can Ada look at acme/graph#4?",
  "",
  "[2026-11-10T02:00:00+00:00] Ada Lovelace [reply in thread 1700000000.000100]",
  "Looking.",
  "",
  "[2026-11-11T00:00:00+00:00] Grace Hopper [reply in thread 1700000000.000100]",
  "Merged it myself, done.",
].join("\n");

const ctxStub: RunCtx = async (args) => {
  const pointer = args.at(-1);
  if (args.includes("--thread") && pointer === "slack:C1/1") return resolved(THREAD);
  if (args.includes("--thread") && pointer === "slack:C1/2") {
    return resolved(
      "[2026-11-11T00:00:00+00:00] Grace Hopper [top-level]\nMerged it myself, done."
    );
  }
  if (pointer === "slack:C1/2") {
    return resolved(
      "[2026-11-11T00:00:00+00:00] Grace Hopper [top-level]\nMerged it myself, done."
    );
  }
  return { code: 1, stdout: "", stderr: `no such pointer ${pointer}`, timedOut: false };
};

const dispatchGetStub: DispatchGet = async (path) => {
  if (path === "/api/v1/projects") {
    return { status: 200, body: { projects: [{ key: "ACME", default_repo: null }] } };
  }
  if (path.startsWith("/api/v1/asks/open?")) {
    const asOf = new URLSearchParams(path.split("?")[1]).get("as_of");
    return { status: 200, body: asOf === null ? { asks: [] } : { as_of: asOf, asks: [] } };
  }
  return { status: 404, body: {} };
};

const ghTimeline: GhGet = async (path) => {
  if (path.startsWith("repos/acme/graph/issues/4/timeline?")) {
    return {
      status: 200,
      body: [
        {
          event: "review_requested",
          created_at: "2026-11-10T01:30:00Z",
          requested_reviewer: { login: "ada" },
        },
        { event: "merged", created_at: "2026-11-11T06:00:00Z" },
        { event: "closed", created_at: "2026-11-11T06:00:00Z" },
      ],
    };
  }
  return { status: 404, body: {} };
};

function packetDeps(over: Partial<PacketDeps> = {}): PacketDeps {
  return {
    ctx: ctxStub,
    dispatchGet: dispatchGetStub,
    dispatchRead: async (key, asOf) =>
      key === "ACME-3"
        ? {
            ok: true,
            text: asOf === null ? "ACME-3 · done\n" : `Left out at ${asOf}: Links\nACME-3 · todo\n`,
          }
        : { ok: false, text: "not found" },
    gh: ghTimeline,
    recordsProject: "ACME",
    person: "Ada Lovelace",
    projects: new Set(["ACME"]),
    ...over,
  };
}

const OPEN_V1: RecordVersion = {
  commit: "c1",
  at: T0,
  session: null,
  text: recordText({
    status: "open",
    sources: ["slack:C1/1"],
    tracked_by: ["https://github.com/acme/graph/pull/4"],
    body: "Tracked in ACME-3.",
  }),
};
const CLOSED_V2: RecordVersion = {
  commit: "c2",
  at: T2,
  session: null,
  text: recordText({ status: "answered", sources: ["slack:C1/1", "slack:C1/2"] }),
};
const EVENT: OutcomeEvent = {
  path: "questions/a.md",
  outcome: "hand_on",
  from: T0,
  cut: CUT,
  at: T2,
  commit: "c2",
  evidence: ["slack:C1/2"],
};

function headers(text: string): string[] {
  return text.split("\n").filter((line) => /^\[\d{4}-/.test(line));
}

test("buildPacket keeps only messages dated at or before the cut", async () => {
  const root = directories("packets");
  const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), { root, cut: true });

  expect(packet.excluded).toBeNull();
  expect(readFileSync(join(packet.dir, "record.md"), "utf8")).toBe(OPEN_V1.text);
  expect(headers(readFileSync(join(packet.dir, "thread-0.md"), "utf8"))).toHaveLength(2);
  expect(await packetViolations(packet.dir, CUT)).toEqual([]);
});

test("a packet built without the cut is named by packetViolations", async () => {
  const root = directories("packets");
  const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), { root, cut: false });

  expect(headers(readFileSync(join(packet.dir, "thread-0.md"), "utf8"))).toHaveLength(3);
  const violations = await packetViolations(packet.dir, CUT);
  const inThread = violations.filter((v) => v.startsWith("thread-0.md"));
  expect(inThread).toHaveLength(1);
  expect(inThread[0]).toContain("2026-11-11T00:00:00");
});

test("a thread whose text no message header dates is refused, since it cannot be held to the cut", async () => {
  // A source ctx renders as text with no `[time] author` header, such as a document.
  const undated: RunCtx = async (args, options) =>
    args.includes("--thread") && args.at(-1) === "slack:C1/1"
      ? resolved("The renewal was signed on 2026-11-11, after the cut.")
      : ctxStub(args, options);
  const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps({ ctx: undated }), {
    root: directories("packets"),
    cut: true,
  });
  expect(await packetViolations(packet.dir, CUT)).toContain(
    "thread-0.md: text with no dated message header, so it cannot be held to the cut"
  );
  // Control: the same packet with every thread dated at or before the cut has no violation.
  const dated = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), {
    root: directories("packets"),
    cut: true,
  });
  expect(await packetViolations(dated.dir, CUT)).toEqual([]);
});

test("the GitHub state is replayed to the cut", async () => {
  const at = (cut: boolean) =>
    buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), { root: directories("packets"), cut });
  const read = (dir: string) =>
    JSON.parse(readFileSync(join(dir, "github-acme-graph-4.json"), "utf8"));

  expect(read((await at(true)).dir)).toMatchObject({
    state: "open",
    merged: false,
    requested_reviewers: ["ada"],
  });
  expect(read((await at(false)).dir)).toMatchObject({ state: "closed", merged: true });
});

test("the packet's work item gives the owner role only for the owner's name", async () => {
  const owned: RecordVersion = {
    ...OPEN_V1,
    text: OPEN_V1.text.replace("owner: unassigned", 'owner: "Ada Lovelace"'),
  };
  expect(owned.text).not.toBe(OPEN_V1.text);
  const roles = async (version: RecordVersion) => {
    const packet = await buildPacket(EVENT, [version], packetDeps(), {
      root: directories("packets"),
      cut: true,
    });
    return JSON.parse(readFileSync(join(packet.dir, "work-item.json"), "utf8")).roles;
  };

  expect(await roles(OPEN_V1)).toEqual(["waiting_on"]);
  expect(await roles(owned)).toEqual(["owner", "waiting_on"]);
});

test("the packet status has the live packet's shape: what was skipped and what it holds in part", async () => {
  const pointers = Array.from({ length: 13 }, (_, i) => `slack:C9/${i}`);
  const many: RecordVersion = {
    ...OPEN_V1,
    text: recordText({ status: "open", sources: pointers }),
  };
  const ctx: RunCtx = async (args) =>
    resolved(`[2026-11-10T01:00:00+00:00] Grace Hopper [top-level]\nAbout ${args.at(-1)}`);
  const packet = await buildPacket(EVENT, [many], packetDeps({ ctx }), {
    root: directories("packets"),
    cut: true,
  });

  expect(JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8"))).toEqual({
    skipped: [],
    cut: ["cited threads: 13 named, the first 12 read"],
  });
});

test("the draw never takes two events of one record with the same outcome and span", () => {
  const twin: OutcomeEvent = { ...EVENT, evidence: ["slack:C1/3"] };
  expect(drawCases([EVENT, twin], 50, 7)).toHaveLength(1);
  expect(drawCases([EVENT, { ...twin, cut: "2026-11-10T22:00:00Z" }], 50, 7)).toHaveLength(2);
});

test("the judge runs with its own HOME and the judge profile", async () => {
  const root = directories("judge");
  process.env.DISPATCH_TOKEN = "dispatch-secret";
  process.env.GH_TOKEN = "gh-secret";
  const request = () =>
    caseJudgeRequest({
      omp: "/opt/omp/bin/omp",
      dir: join(root, "case"),
      homes: join(root, "homes"),
      model: "acme-model-1",
      modelsFile: null,
    });
  const first = await request();
  const second = await request();
  const command = judgeCommand(first);

  expect(first.home).not.toBe(second.home);
  expect(first.home.startsWith(join(root, "homes"))).toBe(true);
  expect(first.home).not.toBe(savedEnv.HOME);
  expect(command.env.HOME).toBe(first.home);
  expect(first.settings.startsWith(first.home)).toBe(true);
  expect(command.cmd).toContain("--no-tools");
  const after = (flag: string) => command.cmd[command.cmd.indexOf(flag) + 1];
  expect(after("--profile")).toBe(JUDGE_PROFILE);
  expect(after("--config")).toBe(first.settings);
  const allowed = ["HOME", "PATH", "TMPDIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"];
  expect(Object.keys(command.env).filter((name) => !allowed.includes(name))).toEqual([]);
  expect(Object.values(command.env)).not.toContain("dispatch-secret");
  expect(Object.values(command.env)).not.toContain("gh-secret");
});

test("a judge run that called, or was offered, any tool is excluded as contaminated, never scored", () => {
  const clean = readFileSync(FIXTURE, "utf8");
  const called = clean.replace(
    '"content":[{"type":"text","text":"The pull',
    '"content":[{"type":"toolCall","name":"read","arguments":{"path":"/etc/hosts"}},{"type":"text","text":"The pull'
  );
  const offered = clean.replace('"declared":[]', '"declared":["read"]');
  expect([called, offered]).not.toContain(clean);

  const answers = [clean, called, offered].map((stream) =>
    judgeAnswerOf({ ...readJudgeStream(stream), failure: null })
  );
  expect(answers.map((a) => a.excluded?.as ?? null)).toEqual([
    null,
    "contaminated",
    "contaminated",
  ]);
  const score = scoreBacktest(
    answers.map((answer, i) => ({ expected: "close", answer, dir: `case-${i}` }))
  );
  expect(score.excluded.contaminated).toBe(2);
  expect(score.overall).toMatchObject({ agreed: 1, total: 1 });
});

test("a judge run with a model call that carried no price is left out as unpriced, never as contaminated", () => {
  const clean = readFileSync(FIXTURE, "utf8");
  const unpriced = clean.replace('"usage":{"cost":{"total":0.25}},', "");
  expect(unpriced).not.toBe(clean);

  const answer = judgeAnswerOf({ ...readJudgeStream(unpriced), failure: null });
  expect(answer.excluded?.as).toBe("unpriced");
  const score = scoreBacktest([{ expected: "close", answer, dir: "case-0" }]);
  expect(score.excluded).toMatchObject({ contaminated: 0, unpriced: 1 });
  expect(score.overall.total).toBe(0);
});

function answer(verdict: JudgeAnswer["verdict"], over: Partial<JudgeAnswer> = {}): JudgeAnswer {
  return { verdict, text: "", excluded: null, ...over };
}

/** The exact binomial tail P(X >= s) for n trials at rate p, the bound's definition. */
function tailAtLeast(s: number, n: number, p: number): number {
  let total = 0;
  for (let k = s; k <= n; k += 1) {
    let choose = 1;
    for (let i = 1; i <= k; i += 1) choose = (choose * (n - k + i)) / i;
    total += choose * p ** k * (1 - p) ** (n - k);
  }
  return total;
}

test("scoreBacktest gives 18 of 20 and a lower bound of 0.755", () => {
  const rows = Array.from({ length: 20 }, (_, i) => ({
    expected: "close" as const,
    answer: answer(i < 18 ? "close" : "link"),
    dir: `case-${i}`,
  }));
  const score = scoreBacktest(rows);

  expect(score.overall.agreed).toBe(18);
  expect(score.overall.total).toBe(20);
  expect(score.overall.lower).toBeCloseTo(0.755, 3);
  const lower = clopperPearsonLower(18, 20, DEFAULT_CONFIDENCE);
  expect(tailAtLeast(18, 20, lower)).toBeCloseTo(1 - DEFAULT_CONFIDENCE, 6);
});

test("a known-wrong verdict scores as disagreement", () => {
  const score = scoreBacktest([
    { expected: "hand_on", answer: answer("close"), dir: "a" },
    { expected: "link", answer: answer(null), dir: "b" },
  ]);
  expect(score.overall).toMatchObject({ agreed: 0, total: 2 });
  expect(score.byClass.hand_on).toMatchObject({ agreed: 0, total: 1 });
  expect(score.confusion.hand_on.close).toBe(1);
  expect(score.confusion.link.none).toBe(1);
});

test("alwaysAsk agrees only with the ask cases", () => {
  const score = scoreBacktest(
    (["ask", "ask", "close", "link"] as const).map((expected, i) => ({
      expected,
      answer: answer("close"),
      dir: `case-${i}`,
    }))
  );
  expect(score.alwaysAsk).toMatchObject({ agreed: 2, total: 4 });
});

interface FixtureCommit {
  at: string;
  message: string;
  files: Record<string, string>;
}

/** A clone made with one `git fast-import`, so each commit has a fixed time. */
function fixtureClone(dir: string, home: string, commits: FixtureCommit[]): void {
  const env = { PATH: process.env.PATH ?? "/usr/bin:/bin", ...versionControlEnvironment(home) };
  const data = (text: string) => `data ${Buffer.byteLength(text)}\n${text}\n`;
  const stream = commits
    .map((c) => {
      const files = Object.entries(c.files).map(
        ([path, text]) => `M 100644 inline ${path}\n${data(text)}`
      );
      const seconds = Date.parse(c.at) / 1000;
      return `commit refs/heads/main\ncommitter Ada Lovelace <ada@example.org> ${seconds} +0000\n${data(c.message)}${files.join("")}\n`;
    })
    .join("");
  for (const [args, stdin] of [
    [["init", "-q", "-b", "main"], undefined],
    [["fast-import", "--quiet"], stream],
  ] as const) {
    const r = Bun.spawnSync(["git", ...args], {
      cwd: dir,
      env,
      stdin: stdin === undefined ? undefined : Buffer.from(stdin),
    });
    if (r.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${r.stderr.toString()}`);
  }
}

interface Run {
  code: number;
  out: string[];
  judged: { dir: string; homes: string }[];
}

async function backtest(
  extra: string[],
  judge: (dir: string) => JudgeAnswer = () => answer("hand_on"),
  more: FixtureCommit[] = []
): Promise<Run & { report: string }> {
  const clone = directories("clone");
  fixtureClone(clone, directories("home"), [
    { at: T0, message: "open it", files: { "questions/a.md": OPEN_V1.text } },
    { at: T2, message: "close it", files: { "questions/a.md": CLOSED_V2.text } },
    ...more,
  ]);
  const work = directories("work");
  const reference = join(work, "graph-items.md");
  writeFileSync(reference, "# Judging a graph item\n");
  const report = join(work, "report.md");
  const run: Run = { code: 0, out: [], judged: [] };
  const deps: AgreementDeps = {
    ctx: () => ctxStub,
    dispatchGet: dispatchGetStub,
    dispatchRead: packetDeps().dispatchRead,
    gh: ghTimeline,
    judge: async (request) => {
      run.judged.push({ dir: request.dir, homes: request.homes });
      return judge(request.dir);
    },
    now: () => new Date("2026-12-01T00:00:00Z"),
    out: (line) => run.out.push(line),
  };
  run.code = await main(
    [
      "backtest",
      "--clone",
      clone,
      "--server",
      SERVER,
      "--person",
      "Ada Lovelace",
      "--github",
      "ada",
      "--email",
      "ada@example.org",
      "--records-project",
      "ACME",
      "--since",
      "2026-11-01T00:00:00Z",
      "--until",
      "2026-11-30T00:00:00Z",
      "--seed",
      "7",
      "--model",
      "acme-model-1",
      "--reference",
      reference,
      "--out",
      report,
      "--work",
      join(work, "run"),
      ...extra,
    ],
    deps
  );
  return { ...run, report };
}

test("the --no-cut control names each case whose packet holds later evidence, and runs no judge", async () => {
  const run = await backtest(["--no-cut"]);

  expect(run.code).toBe(1);
  expect(run.judged).toEqual([]);
  const named = run.out.filter((line) => line.includes("thread-0.md"));
  expect(named).toHaveLength(1);
  expect(named[0]).toContain("questions/a.md");
  expect(named[0]).toContain("2026-11-11T00:00:00");
}, 30_000);

test("the backtest judges each dated case once and writes the report", async () => {
  const run = await backtest([]);

  expect(run.code).toBe(0);
  expect(run.judged).toHaveLength(2);
  expect(new Set(run.judged.map((j) => j.dir)).size).toBe(2);
  expect(readFileSync(run.report, "utf8")).toContain("questions/a.md");
}, 30_000);

test("no scored case is unknown, never a score", async () => {
  const run = await backtest([], () =>
    answer(null, { excluded: { as: "failed", why: "the judge exited 1" } })
  );

  expect(run.code).toBe(2);
  expect(run.out.join("\n")).toContain("UNKNOWN");
}, 30_000);

test("the report names an unpriced judge run as unpriced, not as one that had a tool", async () => {
  const run = await backtest([], () =>
    answer("hand_on", {
      excluded: { as: "unpriced", why: "1 of the judge's model calls carried no price" },
    })
  );
  const report = readFileSync(run.report, "utf8");

  expect(run.code).toBe(2);
  expect(report).toContain("called or were offered a tool or ran an advisor 0");
  expect(report).toContain("with a model call that carried no price 2");
}, 30_000);

test("the backtest counts a record whose sources cannot be read apart from undated outcomes", async () => {
  // ctx answers no pointer slack:C1/7, so the closing source of questions/c.md cannot be read.
  const run = await backtest([], undefined, [
    {
      at: "2026-11-13T00:00:00Z",
      message: "open c",
      files: { "questions/c.md": recordText({ status: "open", sources: ["slack:C1/1"] }) },
    },
    {
      at: "2026-11-14T00:00:00Z",
      message: "close c",
      files: {
        "questions/c.md": recordText({ status: "answered", sources: ["slack:C1/1", "slack:C1/7"] }),
      },
    },
  ]);
  const report = readFileSync(run.report, "utf8");

  expect(run.code).toBe(0);
  expect(run.judged).toHaveLength(2);
  expect(report).toContain("undated outcomes 0");
  expect(report).toContain("unreadable records 1");
  expect(report).toContain("- `questions/c.md`: ");
}, 30_000);

test("the command with no arguments prints its usage and exits 2", () => {
  const r = Bun.spawnSync([process.execPath, SCRIPT], { env: { PATH: process.env.PATH ?? "" } });
  expect(r.exitCode).toBe(2);
  expect(r.stdout.toString()).toContain("usage:");
});

// --- the live outcome reading and the labels, over a runner state directory ---

const NOW = "2026-12-01T00:00:00Z";
const ENTRY_AT = "2026-11-10T12:00:00.000Z";
const TEXT_A = recordText({ status: "open", sources: ["slack:C1/0"] });
const TEXT_B = recordText({ status: "open", sources: ["slack:C1/0", "slack:C1/5"] });
const TEXT_CLOSED = recordText({ status: "answered", sources: ["slack:C1/0", "slack:C1/2"] });

/**
 * Versions newest last; `githubOf` answers them as GitHub does, newest first. GitHub fails every
 * history read of questions/c.md.
 */
const HISTORY: Record<string, { sha: string; at: string; text: string }[]> = {
  "questions/a.md": [
    { sha: "c1", at: T0, text: TEXT_A },
    { sha: "c2", at: "2026-11-10T06:00:00Z", text: TEXT_B },
    { sha: "c3", at: LATER, text: TEXT_A },
    { sha: "c4", at: T2, text: TEXT_CLOSED },
  ],
  "questions/b.md": [{ sha: "d1", at: T0, text: TEXT_A }],
};

const githubOf: GhGet = async (path) => {
  const listing = /^repos\/acme\/graph\/commits\?(.*)$/.exec(path);
  if (listing !== null) {
    const query = new URLSearchParams(listing[1]);
    if (query.get("path") === "questions/c.md") {
      return { status: 502, body: { message: "Server Error" } };
    }
    const versions = HISTORY[query.get("path") ?? ""] ?? [];
    return {
      status: 200,
      body: [...versions]
        .reverse()
        .map((v) => ({ sha: v.sha, commit: { committer: { date: v.at }, message: "update" } })),
    };
  }
  const content = /^repos\/acme\/graph\/contents\/(.+)\?ref=(\w+)$/.exec(path);
  const version = HISTORY[decodeURIComponent(content?.[1] ?? "")]?.find(
    (v) => v.sha === content?.[2]
  );
  return version === undefined
    ? { status: 404, body: {} }
    : {
        status: 200,
        body: { content: Buffer.from(version.text).toString("base64"), encoding: "base64" },
      };
};

const messageCtx: RunCtx = async (args) =>
  args.at(-1) === "slack:C1/2"
    ? resolved("[2026-11-11T12:00:00+00:00] Grace Hopper [top-level]\nDone.")
    : { code: 1, stdout: "", stderr: "no such pointer", timedOut: false };

function entry(id: string, item: string, at: string, over: Partial<GraphEntry> = {}): GraphEntry {
  const verdict: GraphVerdict = "close";
  return {
    kind: "graph_items",
    id,
    at,
    session: "judge-session",
    item,
    revision: sha256Hex(TEXT_A),
    roles: ["waiting_on"],
    mode: "shadow",
    state: "final",
    verdict,
    act: {
      type: "close",
      status: "answered",
      evidence: { source: "slack:C1/0", quote: "Done.", tier: 1 },
    },
    evidence: ["slack:C1/0"],
    reason: "Settled in the thread.",
    sha_after: null,
    sha_expected: null,
    reverse: null,
    ...over,
  };
}

/** Runs `command` over a state directory holding `entries`; `extra` gets the directory. */
async function readState(
  command: string,
  entries: GraphEntry[],
  extra: (state: string) => string[]
): Promise<{ code: number; out: string[]; state: string }> {
  const state = directories("state");
  writeFileSync(
    join(state, "entries.jsonl"),
    entries.map((e) => `${JSON.stringify(e)}\n`).join("")
  );
  const out: string[] = [];
  const code = await main(
    [
      command,
      "--state",
      state,
      "--repository",
      "acme/graph",
      "--server",
      SERVER,
      "--person",
      "Ada Lovelace",
      "--github",
      "ada",
      "--email",
      "ada@example.org",
      ...extra(state),
    ],
    {
      ctx: () => messageCtx,
      dispatchGet: async () => ({ status: 404, body: {} }),
      dispatchRead: async () => ({ ok: false, text: "not read" }),
      gh: githubOf,
      judge: async () => {
        throw new Error("no judge runs here");
      },
      now: () => new Date(NOW),
      out: (line) => out.push(line),
    }
  );
  return { code, out, state };
}

async function labelRows(entries: GraphEntry[], since = "2026-11-01T00:00:00Z") {
  const r = await readState("labels", entries, (state) => [
    "--since",
    since,
    "--out",
    join(state, "labels.json"),
  ]);
  const rows = r.code === 0 ? JSON.parse(readFileSync(join(r.state, "labels.json"), "utf8")) : null;
  return { ...r, rows };
}

test("labels writes one row per final shadow entry with its outcome", async () => {
  const r = await labelRows([
    entry("e1", "questions/a.md", ENTRY_AT),
    entry("e3", "questions/a.md", ENTRY_AT, { state: "in_progress", verdict: null, act: null }),
  ]);
  expect(r.code).toBe(0);
  expect(r.rows).toEqual([
    {
      source: "owner-proxy graph_items shadow",
      labeller: "outcome within 7 days (prx-g14)",
      entry: "e1",
      path: "questions/a.md",
      verdict: "close",
      outcome: "hand_on",
      judged_at: "c1",
    },
  ]);
});

test("judged_at is the newest commit at or before the entry whose text hashes to its revision", async () => {
  // c1 matches, c2 does not, c3 matches again but is after the entry.
  const r = await labelRows([entry("e1", "questions/a.md", ENTRY_AT)]);
  expect(r.rows[0].judged_at).toBe("c1");
});

test("an entry with no outcome after 7 days has outcome null", async () => {
  const r = await labelRows([entry("e2", "questions/b.md", ENTRY_AT)]);
  expect(r.rows).toEqual([
    expect.objectContaining({ entry: "e2", outcome: null, judged_at: "d1" }),
  ]);
});

test("an entry younger than 7 days has outcome null, even with an outcome event", async () => {
  const young = "2026-11-25T00:00:00.000Z";
  const r = await labelRows([entry("e4", "questions/a.md", young)]);
  expect(r.rows).toEqual([expect.objectContaining({ entry: "e4", outcome: null })]);
});

test("an entry made before --since is not written", async () => {
  const r = await labelRows(
    [
      entry("e0", "questions/a.md", ENTRY_AT),
      entry("e5", "questions/b.md", "2026-11-20T00:00:00.000Z"),
    ],
    "2026-11-15T00:00:00Z"
  );
  expect(r.rows.map((row: { entry: string }) => row.entry)).toEqual(["e5"]);
});

test("no entry reads UNKNOWN, exit 2", async () => {
  const r = await labelRows([]);
  expect(r.code).toBe(2);
  expect(r.out.join("\n")).toContain("UNKNOWN");
});

test("an entry whose revision matches no version of its path gives judged_at null, never the newest commit before it", async () => {
  const r = await labelRows([
    entry("e6", "questions/a.md", ENTRY_AT, { revision: sha256Hex("a text no version had\n") }),
  ]);
  expect(r.rows).toEqual([expect.objectContaining({ entry: "e6", judged_at: null })]);
});

test("labels writes no row for a record whose history cannot be read, and says so", async () => {
  const r = await labelRows([
    entry("e1", "questions/a.md", ENTRY_AT),
    entry("e7", "questions/c.md", ENTRY_AT),
  ]);
  expect(r.code).toBe(0);
  expect(r.rows.map((row: { entry: string }) => row.entry)).toEqual(["e1"]);
  const said = r.out.join("\n");
  expect(said).toContain("1 unreadable");
  expect(said).toContain("questions/c.md");
});

test("labels with no record readable reads UNKNOWN, exit 2", async () => {
  const r = await labelRows([entry("e7", "questions/c.md", ENTRY_AT)]);
  expect(r.code).toBe(2);
  expect(r.out.join("\n")).toContain("UNKNOWN");
});

test("outcome scores the window's shadow entries from the state directory", async () => {
  const r = await readState(
    "outcome",
    [entry("e1", "questions/a.md", ENTRY_AT), entry("e2", "questions/b.md", ENTRY_AT)],
    () => ["--since", "2026-11-01T00:00:00Z", "--until", "2026-11-24T00:00:00Z"]
  );
  expect(r.code).toBe(0);
  expect(r.out[0]).toContain("0 of 1 agreed");
  expect(r.out[0]).toContain("1 with no outcome");
});

test("outcome with no scored entry reads UNKNOWN, exit 2", async () => {
  const r = await readState("outcome", [entry("e2", "questions/b.md", ENTRY_AT)], () => [
    "--since",
    "2026-11-01T00:00:00Z",
    "--until",
    "2026-11-24T00:00:00Z",
  ]);
  expect(r.code).toBe(2);
  expect(r.out.join("\n")).toContain("UNKNOWN");
});

test("outcome counts a record whose history cannot be read as unreadable, never as no outcome", async () => {
  const r = await readState(
    "outcome",
    [entry("e1", "questions/a.md", ENTRY_AT), entry("e7", "questions/c.md", ENTRY_AT)],
    () => ["--since", "2026-11-01T00:00:00Z", "--until", "2026-11-24T00:00:00Z"]
  );
  expect(r.code).toBe(0);
  expect(r.out[0]).toContain("0 of 1 agreed");
  expect(r.out[0]).toContain("0 with no outcome");
  expect(r.out[0]).toContain("1 unreadable");
});
