import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { basename, dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import type { GhGet } from "../../owner-proxy/graph/coverage.ts";
import type { RunCtx } from "../../owner-proxy/graph/ctx.ts";
import type { GraphEntry, GraphVerdict } from "../../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import { type CaseJudgeCall, caseJudge, type JudgeAnswer } from "../backtest-judge.ts";
import { type AgreementDeps, type CaseResult, main, skippedCounts } from "../graph-agreement.ts";
import {
  answer,
  CLOSED_V2,
  ctxStub,
  dispatchGetStub,
  EVENT,
  ghTimeline,
  judgedAs,
  LATER,
  notFound,
  OPEN_V1,
  packetDeps,
  recordText,
  resolved,
  T0,
  T2,
} from "./agreement-fixtures.ts";

const directories = temporaryDirectories("graph-agreement");
const SCRIPT = join(import.meta.dir, "..", "graph-agreement.ts");
const SERVER = "http://ctx.example-tailnet.ts.net";
const NO_TOOLS = join(import.meta.dir, "fixtures", "graph-agreement", "omp-json-no-tools.jsonl");

/** A stand-in omp that writes, for each of its runs, what it ran, its directory and its HOME. */
function recordingOmp(dir: string): string {
  const bin = join(dir, "omp");
  const stream = readFileSync(NO_TOOLS, "utf8").trim().replaceAll("'", "'\\''");
  writeFileSync(
    bin,
    `#!/bin/sh
kind=other
for a in "$@"; do case "$a" in get) kind=get;; -p) kind=run;; esac; done
printf '%s\\t%s\\t%s\\n' "$kind" "$(pwd)" "$HOME" >> "${bin}.runs"
case "$*" in
  *advisor.enabled*) printf '{"key":"advisor.enabled","value":false}'; exit 0;;
  *memory.backend*) printf '{"key":"memory.backend","value":"off"}'; exit 0;;
esac
cat >/dev/null
printf '%s\\n' '${stream}'
`
  );
  chmodSync(bin, 0o755);
  return bin;
}

/** The directory whose non-empty `.omp` omp's walk up from `dir` stops at, or null. */
function nearestOmp(dir: string): string | null {
  for (let at = dir; ; at = dirname(at)) {
    const omp = join(at, ".omp");
    if (existsSync(omp) && readdirSync(omp).length > 0) return at;
    if (dirname(at) === at) return null;
  }
}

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
  judged: { dir: string; home: string }[];
  /** The backtest's --work. */
  work: string;
}

/** The record every backtest starts from: questions/a.md, opened at T0 and closed at T2. */
const BASE: FixtureCommit[] = [
  { at: T0, message: "open it", files: { "questions/a.md": OPEN_V1.text } },
  { at: T2, message: "close it", files: { "questions/a.md": CLOSED_V2.text } },
];

async function backtest(
  extra: string[],
  judge: (dir: string) => JudgeAnswer = () => answer("hand_on"),
  more: FixtureCommit[] = [],
  over: Partial<AgreementDeps> = {},
  base: FixtureCommit[] = BASE
): Promise<Run & { report: string }> {
  const clone = directories("clone");
  // One fast-import stream, in commit-time order whatever the order `more` lists its commits in.
  fixtureClone(
    clone,
    directories("home"),
    [...base, ...more].sort((a, b) => Date.parse(a.at) - Date.parse(b.at))
  );
  const work = directories("work");
  // --work's parent holds a .omp, as the operator's home does when --work is under it.
  mkdirSync(join(work, ".omp"));
  writeFileSync(join(work, ".omp", "SYSTEM.md"), "# The operator's own system prompt\n");
  const reference = join(work, "graph-items.md");
  writeFileSync(reference, "# Judging a graph item\n");
  const report = join(work, "report.md");
  const run: Run = { code: 0, out: [], judged: [], work: join(work, "run") };
  const deps: AgreementDeps = {
    ctx: () => ctxStub,
    dispatchGet: dispatchGetStub,
    dispatchRead: packetDeps().dispatchRead,
    gh: ghTimeline,
    judge: async (request) => {
      run.judged.push({ dir: request.dir, home: request.home });
      return judge(request.dir);
    },
    now: () => new Date("2026-12-01T00:00:00Z"),
    out: (line) => run.out.push(line),
    ...over,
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
      run.work,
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

test("the --no-cut control names no case whose packet holds nothing dated after its cut, and names one whose thread does", async () => {
  // A record that names no Dispatch issue and no GitHub item, so only its thread can be dated.
  const plain = (status: string, sources: string[]) =>
    recordText({ status, sources, title: "Does Ada Lovelace renew the acme contract?" });
  const opened = "[2026-11-10T01:00:00+00:00] Grace Hopper [top-level]\nCan Ada renew it?";
  const run = (thread: string) =>
    backtest(
      ["--no-cut"],
      undefined,
      [],
      {
        ctx: () => async (args, options) =>
          args.includes("--thread") && args.at(-1) === "slack:C1/5"
            ? resolved(thread)
            : ctxStub(args, options),
      },
      [
        { at: T0, message: "open it", files: { "questions/a.md": plain("open", ["slack:C1/5"]) } },
        {
          at: T2,
          message: "close it",
          files: { "questions/a.md": plain("answered", ["slack:C1/5", "slack:C1/2"]) },
        },
      ]
    );
  const before = await run(opened);
  expect(before.code).toBe(0);
  expect(before.judged).toEqual([]);
  // A case line names the record; the summary line does not.
  expect(before.out.filter((line) => line.includes("questions/a.md"))).toEqual([]);
  // Control: the same record whose thread has a message after the first case's cut is named.
  const after = await run(
    `${opened}\n\n[2026-11-11T00:00:00+00:00] Grace Hopper [reply in thread 1700000000.000100]\nRenewed.`
  );
  expect(after.code).toBe(1);
  expect(after.judged).toEqual([]);
  const named = after.out.filter((line) => line.includes("questions/a.md"));
  expect(named).toHaveLength(1);
  expect(named[0]).toContain("thread-0.md: a message of 2026-11-11T00:00:00");
}, 30_000);

test("the backtest judges each dated case once and writes the report", async () => {
  const run = await backtest([]);

  expect(run.code).toBe(0);
  expect(run.judged).toHaveLength(2);
  expect(new Set(run.judged.map((j) => j.dir)).size).toBe(2);
  const report = readFileSync(run.report, "utf8");
  expect(report).toContain("questions/a.md");
  expect(report).toContain("| Outcome | Agreed | Total | 95% lower bound |");
}, 30_000);

test("each case's judge runs, and its settings are read, in a home of its own that holds its packet, whatever is above --work", async () => {
  const omp = recordingOmp(directories("omp"));
  const judge = caseJudge(async () => ({ omp, modelsFile: null }));
  const calls: CaseJudgeCall[] = [];
  const run = await backtest([], undefined, [], {
    judge: (call) => {
      calls.push(call);
      return judge(call);
    },
  });
  const runs = readFileSync(`${omp}.runs`, "utf8")
    .trim()
    .split("\n")
    .map((line) => line.split("\t") as [string, string, string]);

  // Control: omp's walk up from --work itself stops at the .omp of --work's parent.
  expect(nearestOmp(run.work)).toBe(dirname(run.work));
  const homes = calls.map((call) => call.home);
  expect(new Set(homes).size).toBe(2);
  // Per case, the two settings reads and the judgement.
  expect(runs.map(([kind]) => kind).sort()).toEqual(["get", "get", "get", "get", "run", "run"]);
  for (const [, cwd, home] of runs) {
    expect(homes).toContain(home);
    expect(cwd.startsWith(`${home}/`)).toBe(true);
    expect(nearestOmp(cwd)).toBe(home);
  }
}, 30_000);

test("no scored case is unknown, never a score", async () => {
  const run = await backtest([], () =>
    answer(null, { excluded: { as: "failed", why: "the judge exited 1" } })
  );

  expect(run.code).toBe(2);
  expect(run.out.join("\n")).toContain("UNKNOWN");
}, 30_000);

test("a judge whose setup fails, as with no omp to run, gives each case a failed answer, counted as failed and never scored", async () => {
  const judge = caseJudge(async () => {
    throw new Error("no omp on PATH");
  });
  const run = await backtest([], undefined, [], { judge });
  const report = readFileSync(run.report, "utf8");

  expect(run.code).toBe(2);
  expect(run.out.join("\n")).toContain("UNKNOWN");
  expect(report).toContain("that failed 2;");
  expect(report.match(/: failed: Error: no omp on PATH\. Packet: /g)).toHaveLength(2);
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
  expect(report).toContain("undated outcomes 0;");
  expect(report).toContain("unreadable records 1");
  expect(report).toContain("- `questions/c.md`: ");
}, 30_000);

test("no case directory names the record or the outcome its judge is scored against", async () => {
  const run = await backtest([]);

  expect(run.judged).toHaveLength(2);
  for (const { dir } of run.judged) {
    const name = basename(dir);
    expect(name).toMatch(/^case-[A-Za-z0-9]{6}$/);
    for (const leak of ["questions", "hand_on", "close", "link"]) expect(name).not.toContain(leak);
  }
  // The report keeps each directory's case, in the backtest's own record.
  const report = readFileSync(run.report, "utf8");
  for (const { dir } of run.judged) expect(report).toContain(dir);
}, 30_000);

test("the backtest leaves out an answer the judge's caller would refuse, and counts it apart", async () => {
  const run = await backtest([], () => judgedAs({ verdict: "hand_on", act: {}, reason: "r" }));
  const report = readFileSync(run.report, "utf8");

  expect(run.code).toBe(2);
  expect(report).toContain("whose answer the judge's caller would refuse 2");
}, 30_000);

test("the backtest refuses a case whose packet holds a thread it cannot hold to the cut, before its judge runs, and counts it", async () => {
  // ctx renders slack:C1/8 with no message header, so nothing dates its text by the cut.
  const ctx: RunCtx = async (args, options) =>
    args.includes("--thread") && args.at(-1) === "slack:C1/8"
      ? resolved("The renewal was signed on 2026-11-14, after the cut.")
      : ctxStub(args, options);
  const run = await backtest(
    [],
    undefined,
    [
      {
        at: "2026-11-13T00:00:00Z",
        message: "open e",
        files: { "questions/e.md": recordText({ status: "open", sources: ["slack:C1/8"] }) },
      },
      {
        at: "2026-11-14T00:00:00Z",
        message: "close e",
        files: {
          "questions/e.md": recordText({
            status: "answered",
            sources: ["slack:C1/8", "slack:C1/2"],
          }),
        },
      },
    ],
    { ctx: () => ctx }
  );
  const report = readFileSync(run.report, "utf8");
  const judgedPaths = run.judged.map(
    ({ dir }) => JSON.parse(readFileSync(join(dir, "record.json"), "utf8")).path
  );

  // questions/a.md's two cases are judged in the same run, so the judge was reachable.
  expect(judgedPaths).toEqual(["questions/a.md", "questions/a.md"]);
  expect(report).toContain("packets with evidence after their cut, or with no date 1.");
  expect(report).toMatch(
    /- `questions\/e\.md` at 2026-11-13T23:59:59Z, expected close: refused: thread-0\.md: text with no dated message header/
  );
}, 30_000);

test("the report names the model that answered beside the one asked for", async () => {
  const run = await backtest([], () => answer("hand_on", { models: ["acme-model-1-20261201"] }));
  const report = readFileSync(run.report, "utf8");

  expect(report).toContain("acme-model-1-20261201");
}, 30_000);

test("the backtest counts only the undated outcomes shown within its window", async () => {
  // questions/d.md closed on 2026-10-05 on a source ctx cannot find, before the window, and changed
  // again inside it.
  const run = await backtest([], undefined, [
    {
      at: "2026-10-01T00:00:00Z",
      message: "open d",
      files: { "questions/d.md": recordText({ status: "open", sources: ["slack:C1/1"] }) },
    },
    {
      at: "2026-10-05T00:00:00Z",
      message: "close d",
      files: {
        "questions/d.md": recordText({ status: "answered", sources: ["slack:C1/1", "slack:C1/9"] }),
      },
    },
    {
      at: "2026-11-15T00:00:00Z",
      message: "reopen d",
      files: {
        "questions/d.md": recordText({ status: "open", sources: ["slack:C1/1", "slack:C1/9"] }),
      },
    },
  ]);
  const report = readFileSync(run.report, "utf8");

  expect(run.code).toBe(0);
  expect(report).toContain("undated outcomes 0;");
}, 30_000);

test("the --no-cut control prints each unreadable packet and calls no run of only unreadable packets clean", async () => {
  const run = await backtest(["--no-cut"], undefined, [], {
    dispatchRead: async () => ({ ok: false, text: "dispatch is down" }),
  });
  const said = run.out.join("\n");

  expect(run.code).toBe(2);
  expect(run.out.filter((line) => line.includes("dispatch is down"))).toHaveLength(2);
  expect(said).toContain("UNKNOWN");
  expect(said).not.toContain("none of");
}, 30_000);

test("the report counts each unreadable packet apart, and its case line names it unreadable", async () => {
  const run = await backtest([], undefined, [], {
    dispatchRead: async () => ({ ok: false, text: "dispatch is down" }),
  });
  const report = readFileSync(run.report, "utf8");

  expect(run.judged).toEqual([]);
  expect(report).toContain("unreadable packets 2; packets with evidence after their cut");
  expect(report).toContain("or with no date 0.");
  expect(
    report.match(/: unreadable: dispatch read --issue \S+: dispatch is down\. Packet: /g)
  ).toHaveLength(2);
}, 30_000);

test("a skipped case is counted by its kind, whatever its reason says", () => {
  const skipped = (as: "unreadable" | "refused", why: string): CaseResult => ({
    event: EVENT,
    dir: "case-0",
    outcome: { skipped: as, why },
  });
  const judged: CaseResult = {
    event: EVENT,
    dir: "case-1",
    outcome: { answer: answer("hand_on") },
  };
  const worded = [
    skipped("unreadable", "dispatch read --issue ACME-3: dispatch is down"),
    skipped("refused", "thread-0.md: text with no dated message header"),
    judged,
  ];
  // The same cases, each reason reworded to start with the other kind's name.
  const reworded = [
    skipped("unreadable", "refused by Dispatch: ACME-3"),
    skipped("refused", "unreadable thread-0.md"),
    judged,
  ];
  expect(skippedCounts(worded)).toEqual({ unreadable: 1, refused: 1 });
  expect(skippedCounts(reworded)).toEqual({ unreadable: 1, refused: 1 });
});

test("the command with no arguments prints its usage and exits 2", () => {
  const r = Bun.spawnSync([process.execPath, SCRIPT], { env: { PATH: process.env.PATH ?? "" } });
  expect(r.exitCode).toBe(2);
  expect(r.stdout.toString()).toContain("usage:");
});

// --- the live outcome reading and the labels, over a state directory of the judge runs ---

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
  // Closed on a source ctx cannot find, so its outcome has no date.
  "questions/d.md": [
    { sha: "f1", at: T0, text: TEXT_A },
    {
      sha: "f2",
      at: T2,
      text: recordText({ status: "answered", sources: ["slack:C1/0", "slack:C1/9"] }),
    },
  ],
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

const messageCtx: RunCtx = async (args) => {
  const pointer = args.at(-1) ?? "";
  if (pointer === "slack:C1/2") {
    return resolved("[2026-11-11T12:00:00+00:00] Grace Hopper [top-level]\nDone.");
  }
  if (pointer === "slack:C1/9") return notFound(pointer);
  return { code: 1, stdout: "", stderr: "no such pointer", timedOut: false };
};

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

test("outcome counts a verdict whose outcome has no date apart from one with no outcome, and prints it", async () => {
  const r = await readState(
    "outcome",
    [entry("e1", "questions/a.md", ENTRY_AT), entry("e8", "questions/d.md", ENTRY_AT)],
    () => ["--since", "2026-11-01T00:00:00Z", "--until", "2026-11-24T00:00:00Z"]
  );
  expect(r.code).toBe(0);
  expect(r.out[0]).toContain("0 of 1 agreed");
  expect(r.out[0]).toContain("0 with no outcome");
  expect(r.out[0]).toContain("1 with an outcome that has no date");
  expect(r.out.filter((line) => line.includes("e8 questions/d.md"))).toHaveLength(1);
});

test("labels writes no row for a verdict whose outcome has no date, and names it", async () => {
  const r = await labelRows([
    entry("e1", "questions/a.md", ENTRY_AT),
    entry("e8", "questions/d.md", ENTRY_AT),
  ]);
  expect(r.code).toBe(0);
  expect(r.rows.map((row: { entry: string }) => row.entry)).toEqual(["e1"]);
  const said = r.out.join("\n");
  expect(said).toContain("1 with an outcome that has no date");
  expect(r.out.filter((line) => line.includes("e8 questions/d.md"))).toHaveLength(1);
});
