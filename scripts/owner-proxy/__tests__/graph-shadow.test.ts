import { afterEach, beforeEach, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { CtxResult, RunCtx } from "../graph/ctx.ts";
import { type GraphEntry, parseGraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import type { JudgeRun } from "../graph/judge.ts";
import { main, type ShadowDeps } from "../graph/shadow.ts";

let state: string;
beforeEach(() => {
  state = mkdtempSync(join(tmpdir(), "graph-shadow-"));
});
afterEach(() => rmSync(state, { recursive: true, force: true }));

const CONFIG = {
  owner: { email: "ada@example.org", github: "ada" },
  records: "dispatch://REC",
  kinds: { code_owner_reviews: "shadow", graph_items: "shadow" },
  graph: { person: "Ada Lovelace", server: "http://ctx.example.ts.net", repository: "acme/graph" },
  due: { graph_item: "24h" },
  github: { orgs: ["acme"], teams: ["acme/infra"] },
};

function recordText(path: string): string {
  return `---\ntype: question\ntitle: "About ${path}"\nstatus: open\nowner: unassigned\nwaiting_on:\n  - Ada Lovelace\nquotes:\n  - quote: "Can you decide?"\n    source: slack:C1/1\n    tier: 1\n---\n\nBody of ${path}.\n`;
}

function openItem(path: string, opened: string): Record<string, unknown> {
  return {
    path,
    sha256: sha256Hex(recordText(path)),
    kind: "question",
    status: "open",
    title: `About ${path}`,
    opened,
    tracked_by: [],
  };
}

function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

interface Harness {
  deps: ShadowDeps;
  calls: string[];
  judged: string[];
  output: string[];
}

function harness(
  over: {
    owner?: Record<string, unknown>[] | CtxResult;
    waiting?: Record<string, unknown>[];
    /** The answers each item's judge gives, one per round, in order. */
    answers?: Record<string, ((dir: string, prompt: string) => Partial<JudgeRun>)[]>;
    config?: Record<string, unknown>;
  } = {}
): Harness {
  const calls: string[] = [];
  const judged: string[] = [];
  const output: string[] = [];
  const owner = over.owner ?? [openItem("questions/a.md", "2026-11-01")];
  const waiting = over.waiting ?? [
    openItem("questions/a.md", "2026-11-01"),
    openItem("questions/b.md", "2026-11-02"),
    openItem("questions/c.md", "2026-11-03"),
  ];
  const run: RunCtx = async (args) => {
    calls.push(`ctx ${args.join(" ")}`);
    if (args[1] === "open") {
      const items = args[2] === "--owner" ? owner : waiting;
      return Array.isArray(items)
        ? ok(JSON.stringify({ version: 1, command: "open", data: { items } }))
        : items;
    }
    if (args[1] === "record" && args[2] === "show") {
      const path = args[3] as string;
      const text = recordText(path);
      return ok(
        JSON.stringify({
          version: 1,
          command: "record show",
          data: { path, sha256: sha256Hex(text), text, frontmatter: { status: "open" } },
        })
      );
    }
    if (args[1] === "resolve") {
      return ok(
        JSON.stringify({
          version: 1,
          command: "resolve",
          data: {
            results: [
              { text: "[2026-11-01T00:00:00+00:00] Grace Hopper\nPlease decide.", error: null },
            ],
          },
        })
      );
    }
    throw new Error(`unexpected ctx ${args.join(" ")}`);
  };
  const answers = over.answers ?? {};
  let n = 0;
  const deps: ShadowDeps = {
    readConfig: async () => over.config ?? CONFIG,
    ctx: () => run,
    dispatchGet: async (path) => {
      calls.push(`GET ${path}`);
      if (path === "/api/v1/settings/project-default-assignees")
        return { status: 200, body: [{ project: "REC", assignee: "ada@example.org" }] };
      if (path === "/api/v1/projects")
        return {
          status: 200,
          body: [
            { key: "REC", default_repo: null },
            { key: "ACME", default_repo: "acme/app" },
          ],
        };
      if (path.startsWith("/api/v1/asks/open")) return { status: 200, body: { asks: [] } };
      return { status: 404, body: {} };
    },
    dispatchRead: async (key) => {
      calls.push(`dispatch read ${key}`);
      return {
        ok: true,
        text: `Key: ${key}\nLink: https://dispatch.example/issues/${key}\nStatus: todo`,
      };
    },
    dispatchSearch: async (query) => {
      calls.push(`dispatch search ${query}`);
      return {
        ok: true,
        text: `1 result for "${query}"\nACME-3 [todo] Renew the contract -> https://dispatch.example/issues/ACME-3`,
      };
    },
    gh: async (path) => {
      calls.push(`gh ${path}`);
      return { status: 404, body: {} };
    },
    judge: async ({ dir, prompt }) => {
      const work = JSON.parse(readFileSync(join(dir, "work-item.json"), "utf8"));
      judged.push(work.item);
      const answer = answers[work.item]?.shift();
      const base: JudgeRun = {
        session: `judge-${++n}`,
        tools: ["read"],
        reads: ["record.md"],
        text: "",
        cost: 0.1,
        failure: null,
      };
      return answer === undefined
        ? { ...base, text: "no answer" }
        : { ...base, ...answer(dir, prompt) };
    },
    reference: async () => "# Judging a graph item\n",
    now: () => new Date("2026-12-10T12:00:00.000Z"),
    newId: (() => {
      let i = 0;
      return () => `01930000-0000-7000-8000-${String(++i).padStart(12, "0")}`;
    })(),
    out: (line) => output.push(line),
  };
  return { deps, calls, judged, output };
}

function fenced(answer: Record<string, unknown>): string {
  return `Reasoning.\n\n\`\`\`json\n${JSON.stringify(answer)}\n\`\`\``;
}

const CLOSE = {
  verdict: "close",
  act: {
    type: "close",
    status: "answered",
    evidence: { source: "slack:C1/1", quote: "Decided: yes.", tier: 1 },
  },
  evidence: ["slack:C1/1"],
  reason: "The counterparty's later message settles it.",
};

const ASK = {
  verdict: "ask",
  act: {
    type: "ask",
    ask_id: null,
    project: "REC",
    reused: false,
    tracked_by: null,
    question: "Do you renew the contract? I recommend yes: the price is unchanged.",
    options: [
      { label: "Renew", description: "One more year at the same price." },
      { label: "Drop", description: "The service stops in January." },
    ],
    drafts: [],
  },
  evidence: ["slack:C1/1"],
  reason: "Only the owner can commit the money.",
};

function entries(): GraphEntry[] {
  return readFileSync(join(state, "entries.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => parseGraphEntry(JSON.parse(line)));
}

function wakes(): Record<string, unknown>[] {
  return readFileSync(join(state, "wakes.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

const A = "questions/a.md";
const B = "questions/b.md";

function byItem(list: GraphEntry[]): GraphEntry[] {
  return [...list].sort((x, y) => (x.item < y.item ? -1 : x.item > y.item ? 1 : 0));
}

test("a shadow wake judges at most two items, oldest first, and logs the verdict each would take", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect([...h.judged].sort()).toEqual([A, B]);
  const finals = byItem(entries().filter((e) => e.state === "final"));
  expect(finals.map((e) => [e.item, e.verdict, e.mode])).toEqual([
    [A, "close", "shadow"],
    [B, "ask", "shadow"],
  ]);
  expect(finals[0]).toMatchObject({
    revision: sha256Hex(recordText(A)),
    roles: ["owner", "waiting_on"],
    sha_after: null,
  });
  expect(finals[0]?.session).toMatch(/^judge-\d$/);
  expect(byItem(entries().filter((e) => e.state === "in_progress")).map((e) => e.item)).toEqual([
    A,
    B,
  ]);
  expect(wakes()).toEqual([
    expect.objectContaining({
      at: "2026-12-10T12:00:00.000Z",
      source: "graph_items",
      ok: true,
      owner: [A],
      waiting_on: [A, B, "questions/c.md"],
      items: 3,
      listed: [A, B],
      running: 0,
      waiting: 1,
    }),
  ]);
  expect(existsSync(join(state, "packets", finals[0]?.id as string, "record.md"))).toBe(true);
});

test("the wake reads and writes nothing but reads: every call is a ctx read, a GET, a Dispatch read or search, or a GitHub GET", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  for (const call of h.calls) {
    expect(call).toMatch(
      /^(ctx --json (open|record show|resolve) |GET \/api\/v1\/|dispatch (read|search) |gh repos\/)/
    );
  }
});

test("an ask verdict's question carries the marker line, and the ask is the records project's", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(ASK) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const ask = entries().find((e) => e.verdict === "ask");
  expect(ask?.act).toMatchObject({ type: "ask", project: "REC", ask_id: null, reused: false });
  expect(ask?.act?.type === "ask" && ask.act.question.split("\n")).toContain(
    `Owner proxy graph item: ${A}`
  );
});

test("an answer with no verdict is a retry entry, which the next wake resumes under the same id", async () => {
  const h = harness({
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            act: null,
            evidence: [],
            reason: "The thread is cut off.",
          }),
        }),
        () => ({ text: fenced(CLOSE) }),
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const retry = entries().find((e) => e.state === "retry");
  expect(retry).toMatchObject({ item: A, reason: "The thread is cut off." });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect([...h.judged].sort()).toEqual([A, A, B, "questions/c.md"]);
  const latestA = entries()
    .filter((e) => e.item === A)
    .at(-1);
  expect(latestA).toMatchObject({ state: "final", id: retry?.id });
});

test("a first-round need is served from Dispatch and the judge chooses in its second round", async () => {
  const prompts: string[] = [];
  const h = harness({
    answers: {
      [A]: [
        (_dir, prompt) => {
          prompts.push(prompt);
          return {
            text: fenced({
              verdict: null,
              act: null,
              evidence: [],
              reason: "Is it tracked?",
              needs: { search: ["renew contract"], issues: ["ACME-3"] },
            }),
          };
        },
        (dir, prompt) => {
          prompts.push(prompt);
          expect(readFileSync(join(dir, "search-1.md"), "utf8")).toContain("ACME-3");
          expect(existsSync(join(dir, "dispatch-ACME-3.md"))).toBe(true);
          return {
            text: fenced({
              verdict: "link",
              act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] },
              evidence: [],
              reason: "ACME-3 tracks the renewal.",
            }),
          };
        },
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls).toContain("dispatch search renew contract");
  expect(prompts[0]).toContain("Round 1 of 2");
  expect(prompts[1]).toContain("Round 2 of 2");
  expect(entries().find((e) => e.item === A && e.state === "final")?.verdict).toBe("link");
});

test("a judge that called a tool other than read is not believed", async () => {
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced(CLOSE), tools: ["read", "write"] })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state !== "in_progress")).toMatchObject({
    state: "retry",
    reason: "the judge called write, a tool other than read; its answer is not used",
  });
});

test("an act the entry refuses is a retry entry with the refusal", async () => {
  const h = harness({
    answers: {
      [A]: [
        () => ({ text: fenced({ ...CLOSE, act: { type: "link", urls: [] }, verdict: "link" }) }),
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state === "retry")?.reason).toBe(
    "the judge's answer is refused: a link act needs at least one URL"
  );
});

test("an unreadable graph read is logged and judges nothing", async () => {
  const h = harness({ owner: { code: 1, stdout: "", stderr: "", timedOut: false } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
  expect(h.judged).toEqual([]);
  expect(wakes()).toEqual([
    expect.objectContaining({ ok: false, reason: "ctx open --owner exited 1" }),
  ]);
});

test("decide is refused, and a config without the kind reads as off", async () => {
  const decide = harness({ config: { ...CONFIG, kinds: { graph_items: "decide" } } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], decide.deps)).toBe(2);
  expect(decide.output.join("\n")).toContain("judges in shadow only");
  const off = harness({ config: { ...CONFIG, kinds: {} } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], off.deps)).toBe(0);
  expect(off.output).toEqual(["graph_items: off (not in config)"]);
});

test("the report lists the latest wake, the verdicts and what the kind would ask the owner", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.output.length = 0;
  expect(await main(["report", "--state", state], h.deps)).toBe(0);
  const report = h.output.join("\n");
  expect(report).toContain("owner 1, waiting_on 3, 3 items; listed 2, running 0, waiting 1");
  expect(report).toContain("2 items judged: close 1, link 0, hand_on 0, ask 1; retry 0");
  expect(report).toContain("Judge tools called: read 2; any other tool 0");
  expect(report).toContain("## Would ask the owner (1)");
  expect(report).toContain(B);
  expect(report).toContain("Do you renew the contract?");
});
