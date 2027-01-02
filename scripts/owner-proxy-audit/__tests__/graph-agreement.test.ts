import { expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { dispatchApiAnswer } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { GhGet } from "../../owner-proxy/graph/coverage.ts";
import type { RunCtx } from "../../owner-proxy/graph/ctx.ts";
import type { GraphEntry, GraphVerdict } from "../../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import type { OutcomeEvent } from "../../owner-proxy/graph/outcome.ts";
import type { JudgeAnswer } from "../backtest-judge.ts";
import { buildPacket } from "../backtest-packet.ts";
import { type AgreementDeps, main } from "../graph-agreement.ts";
import {
  CLOSED_V2,
  ctxStub,
  dispatchGetStub,
  dispatchGetWithAsks,
  ghTimeline,
  ITEM,
  judgedAs,
  OPEN_V1,
  packetDeps,
  recordText,
  T0,
  T2,
} from "./agreement-fixtures.ts";

const directories = temporaryDirectories("graph-agreement");
const SERVER = "http://ctx.example-tailnet.ts.net";

interface FixtureCommit {
  at: string;
  message: string;
  files: Record<string, string>;
}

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
  work: string;
}

const BASE: FixtureCommit[] = [
  { at: T0, message: "open it", files: { "questions/a.md": OPEN_V1.text } },
  { at: T2, message: "close it", files: { "questions/a.md": CLOSED_V2.text } },
];

async function backtest(
  judge: () => JudgeAnswer,
  dispatchGet: AgreementDeps["dispatchGet"] = dispatchGetStub
): Promise<Run & { report: string; said: string[] }> {
  const clone = directories("clone");
  fixtureClone(clone, directories("home"), BASE);
  const work = directories("work");
  const reference = join(work, "graph-items.md");
  writeFileSync(reference, "# Judging a graph item\n");
  const report = join(work, "report.md");
  const run: Run = { code: 0, work: join(work, "run") };
  const said: string[] = [];
  const deps: AgreementDeps = {
    ctx: () => ctxStub,
    dispatchGet,
    dispatchRead: packetDeps().dispatchRead,
    gh: ghTimeline,
    judge: async () => judge(),
    now: () => new Date("2026-12-01T00:00:00Z"),
    out: (line) => said.push(line),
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
    ],
    deps
  );
  return { ...run, report, said };
}

test("the backtest leaves out an answer the judge's caller would refuse, and counts it apart", async () => {
  const run = await backtest(() => judgedAs({ verdict: "hand_on", act: {}, reason: "r" }));
  const report = readFileSync(run.report, "utf8");

  expect(run.code).toBe(2);
  expect(report).toContain("whose answer the judge's caller would refuse 2");
});

test("the backtest is UNKNOWN when Dispatch's projects are no list", async () => {
  const run = await backtest(
    () => judgedAs({ verdict: "hand_on", act: {}, reason: "r" }),
    async () => ({ status: 200, body: { projects: [] } })
  );

  expect(run.code).toBe(2);
  expect(run.said).toEqual(["graph_items backtest: UNKNOWN: Dispatch returned an invalid list."]);
});

const NOW = "2026-12-01T00:00:00Z";
const ENTRY_AT = "2026-11-10T12:00:00.000Z";
const TEXT_A = recordText({ status: "open", sources: ["slack:C1/0"] });

test("a historical backtest packet excludes current asks returned with HTTP 200", async () => {
  const ask = {
    id: "019a0000-0000-7000-8000-00000000a5c3",
    question: "Can Ada review the pending change?",
    created_at: T0,
    waiting_on_person: "ada@example.org",
    issue: { key: "ACME-3" },
    ref: "dispatch://ACME-3/ask/019a0000-0000-7000-8000-00000000a5c3",
  };
  const event: OutcomeEvent = {
    path: ITEM,
    outcome: "close",
    from: "open",
    at: T2,
    cut: ENTRY_AT,
    commit: CLOSED_V2.commit,
    evidence: ["slack:C1/2"],
  };
  const options = { root: directories("packet"), cut: true };

  const historical = await buildPacket(
    event,
    [OPEN_V1],
    packetDeps({ dispatchGet: dispatchGetWithAsks([ask]) }),
    options
  );
  expect(historical.excluded).toBeNull();
  const open = JSON.parse(readFileSync(join(historical.dir, "asks-open.json"), "utf8"));
  expect(Date.parse(open.as_of)).toBe(Date.parse(ENTRY_AT));
  expect(open.asks).toEqual([{ ref: ask.ref, question: ask.question, created_at: ask.created_at }]);

  const current = await buildPacket(
    event,
    [OPEN_V1],
    packetDeps({ dispatchGet: dispatchGetWithAsks([ask], NOW) }),
    options
  );
  expect(existsSync(join(current.dir, "asks-open.json"))).toBe(false);
  expect(current.excluded).toContain("as_of");
}, 5_000);

for (const withheldAt of [0, 200]) {
  test(`a historical backtest excludes a packet with an ask recipient withheld at offset ${withheldAt}`, async () => {
    const offsets: number[] = [];
    const packet = await buildPacket(
      {
        path: ITEM,
        outcome: "close",
        from: "open",
        at: T2,
        cut: ENTRY_AT,
        commit: CLOSED_V2.commit,
        evidence: ["slack:C1/2"],
      },
      [OPEN_V1],
      packetDeps({
        dispatchGet: async (path) => {
          const offset = Number(
            new URL(path, "https://dispatch.example").searchParams.get("offset")
          );
          offsets.push(offset);
          const withheld = {
            id: "ask-withheld",
            ref: "dispatch://ACME-3/ask/ask-withheld",
            question: "Review it?",
            created_at: T0,
          };
          const asksForOwner = Array.from(
            { length: offset === withheldAt ? 1 : 200 },
            (_, index) => ({
              id: `ask-${offset + index}`,
              ref: `dispatch://ACME-3/ask/ask-${offset + index}`,
              question: "Can Ada review the change?",
              created_at: T0,
              waiting_on_person: "ada@example.org",
            })
          );
          const items = offset === withheldAt ? [withheld, ...asksForOwner] : asksForOwner;
          const notice =
            offset === withheldAt
              ? "the person an ask waits on by its project's default"
              : "the revision of each ask's parts";
          return dispatchApiAnswer(
            0,
            JSON.stringify({ items, limit: 200, offset, total: withheldAt + 2, as_of: ENTRY_AT }),
            `Left out at ${ENTRY_AT}: ${notice}\n`
          );
        },
      }),
      { root: directories("packet"), cut: true }
    );
    expect(offsets).toEqual(withheldAt === 0 ? [0] : [0, 200]);
    expect(packet.excluded).toMatch(/left out.*waiting_on_person/);
    expect(existsSync(join(packet.dir, "asks-open.json"))).toBe(false);
  }, 5_000);
}

test("a historical backtest excludes a packet when an issue read withholds ask wording", async () => {
  const packet = await buildPacket(
    {
      path: ITEM,
      outcome: "close",
      from: "open",
      at: T2,
      cut: ENTRY_AT,
      commit: CLOSED_V2.commit,
      evidence: ["slack:C1/2"],
    },
    [OPEN_V1],
    packetDeps({
      dispatchRead: async () => ({
        ok: true,
        text: `Left out at ${ENTRY_AT}: the question of each ask whose wording a restore changed\nACME-3 · todo\n`,
      }),
    }),
    { root: directories("packet"), cut: true }
  );
  expect(packet.excluded).toEqual(
    "dispatch read --issue ACME-3 left out /open_asks/*/question at the cut"
  );
  expect(existsSync(join(packet.dir, "dispatch-ACME-3.md"))).toBe(false);
}, 5_000);

const HISTORY: Record<string, { sha: string; at: string; text: string }[]> = {
  "questions/b.md": [{ sha: "d1", at: T0, text: TEXT_A }],
};

const githubOf: GhGet = async (path) => {
  const listing = /^repos\/acme\/graph\/commits\?(.*)$/.exec(path);
  if (listing !== null) {
    const query = new URLSearchParams(listing[1]);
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

const messageCtx: RunCtx = async () => ({
  code: 1,
  stdout: "",
  stderr: "no such pointer",
  timedOut: false,
});

function entry(id: string, item: string, at: string): GraphEntry {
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
  };
}

async function runOutcome(
  entries: GraphEntry[],
  since: string
): Promise<{ code: number; out: string[] }> {
  const state = directories("state");
  writeFileSync(
    join(state, "entries.jsonl"),
    entries.map((e) => `${JSON.stringify(e)}\n`).join("")
  );
  const out: string[] = [];
  const code = await main(
    [
      "outcome",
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
      "--since",
      since,
      "--until",
      "2026-11-24T00:00:00Z",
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
  return { code, out };
}

test("outcome leaves out a verdict made before --since and an entry that is not final", async () => {
  const later = "2026-11-20T00:00:00.000Z";
  const r = await runOutcome(
    [
      entry("e1", "questions/a.md", ENTRY_AT),
      { ...entry("e3", "questions/a.md", later), state: "in_progress", verdict: null, act: null },
      { ...entry("e5", "questions/b.md", later), state: "retry" },
      entry("e2", "questions/b.md", later),
    ],
    "2026-11-15T00:00:00Z"
  );
  expect(r.code).toBe(2);
  expect(r.out[0]).toContain("no shadow verdict of 4 entries read");
  expect(r.out[0]).toContain(
    "(1 with no outcome; 0 with an outcome that has no date; 0 unreadable)"
  );
});
