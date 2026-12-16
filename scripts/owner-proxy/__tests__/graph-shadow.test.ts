import { beforeEach, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { CtxResult, RunCtx } from "../graph/ctx.ts";
import { type GraphEntry, parseGraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import type { JudgeRun } from "../graph/judge.ts";
import { main, type ShadowDeps } from "../graph/shadow.ts";

const scratch = temporaryDirectories("graph-shadow");
let state: string;
beforeEach(() => {
  state = scratch();
});

const CONFIG = {
  owner: { email: "ada@example.org", github: "ada" },
  records: "dispatch://REC",
  kinds: { code_owner_reviews: "shadow", graph_items: "shadow" },
  graph: {
    person: "Ada Lovelace",
    server: "http://ctx.example-tailnet.ts.net",
    repository: "acme/graph",
  },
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
    /** What the judge's effective-settings check answers; null is isolated. */
    isolation?: string | null;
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
    dispatchSearch: async (query, project) => {
      calls.push(`dispatch search ${query}${project === null ? "" : ` in ${project}`}`);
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
        tools: [],
        declared: [],
        advisor: 0,
        models: ["test-model"],
        text: "",
        cost: 0.1,
        unpriced: 0,
        failure: null,
      };
      return answer === undefined
        ? { ...base, text: "no answer" }
        : { ...base, ...answer(dir, prompt) };
    },
    checkJudge: async () => over.isolation ?? null,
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

test.each([
  [
    "a judge that asked for a local file outside its packet",
    { tools: ["read"] },
    "the judge called read; a judge has no tools, so its answer is not used",
  ],
  [
    "a judge that fetched a URL",
    { tools: ["fetch"] },
    "the judge called fetch; a judge has no tools, so its answer is not used",
  ],
  [
    "a judge that was offered a tool",
    { declared: ["read", "write"] },
    "the judge was offered read, write; a judge has no tools, so its answer is not used",
  ],
  [
    "a judge whose stream shows no tool list",
    { declared: null },
    "the judge's stream shows no tool list, so its tools are unknown",
  ],
  [
    "a judge with an advisor beside it",
    { advisor: 1 },
    "an advisor ran beside the judge, so its answer is not used",
  ],
] as [string, Partial<JudgeRun>, string][])("%s is not believed", async (_name, run, reason) => {
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced(CLOSE), ...run })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state !== "in_progress")).toMatchObject({
    state: "retry",
    reason,
  });
  // Control: the same answer from a judge with no tool, no offered tool and no advisor is final.
  expect(entries().find((e) => e.item === B && e.state !== "in_progress")).toMatchObject({
    state: "final",
    verdict: "close",
  });
});

test("a judge whose effective settings are not isolated stops the wake before any judge runs", async () => {
  const h = harness({ isolation: "the judge's advisor.enabled is true, not false" });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
  expect(h.judged).toEqual([]);
  expect(wakes()).toEqual([
    expect.objectContaining({
      ok: false,
      reason: "the judge is not isolated: the judge's advisor.enabled is true, not false",
    }),
  ]);
});

test("the judge's message holds the whole packet, each file under its name", async () => {
  const prompts: string[] = [];
  const h = harness({
    answers: {
      [A]: [
        (_dir, prompt) => {
          prompts.push(prompt);
          return { text: fenced(CLOSE) };
        },
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(prompts[0]).toContain("### work-item.json");
  expect(prompts[0]).toContain("### record.md");
  expect(prompts[0]).toContain("Body of questions/a.md.");
  expect(prompts[0]).toContain("Please decide.");
});

test("the config's model goes to the judge, and a judgement the owner reversed is logged as reversed", async () => {
  const models: string[] = [];
  const h = harness({
    config: { ...CONFIG, model: "acme/judge-model" },
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            act: null,
            evidence: [],
            reason: "Reversed by the owner.",
            reversed: true,
          }),
        }),
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  const judge = h.deps.judge;
  h.deps.judge = async (request) => {
    models.push(request.model);
    return judge(request);
  };
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(models).toEqual(["acme/judge-model", "acme/judge-model"]);
  expect(entries().find((e) => e.item === A && e.state !== "in_progress")).toMatchObject({
    state: "reversed",
    verdict: null,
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
  expect(report).toContain("Judge runs 2: tool calls 0, tools offered 0, advisor events 0");
  expect(report).toContain("Judge cost: $0.20 over 2 judge runs");
  expect(report).toContain("Judge models: test-model");
  expect(report).toContain("## Would ask the owner (1)");
  expect(report).toContain(B);
  expect(report).toContain("Do you renew the contract?");
});

test("an ask with no question is refused, never an ask of the marker line alone", async () => {
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...ASK, act: { ...ASK.act, question: "" } }) })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state !== "in_progress")).toMatchObject({
    state: "retry",
    reason: "the judge's answer is refused: act.question must not be empty",
  });
});

test("a wake record of another shape stops the wake, never reads as no earlier read", async () => {
  const partial = { at: "2026-12-10T11:00:00.000Z", source: "graph_items", ok: true };
  writeFileSync(join(state, "wakes.jsonl"), `${JSON.stringify({ ...partial, waiting_on: [A] })}\n`);
  await expect(
    main(["wake", "--config", "c.yaml", "--state", state], harness().deps)
  ).rejects.toThrow("wakes.jsonl record 1: a readable wake without its paths and counts");
});

test("the report stops on a judge run it cannot count, never counts it as no tool", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const dir = join(state, "judgements");
  writeFileSync(join(dir, readdirSync(dir)[0] as string), JSON.stringify({ item: A, round: 1 }));
  await expect(main(["report", "--state", state], h.deps)).rejects.toThrow(
    "holds no tools, offered tools, advisor, cost and models"
  );
});

test("github orgs that are not a list refuse the config, never read as no organization", async () => {
  const h = harness({ config: { ...CONFIG, github: { orgs: "acme", teams: [] } } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(2);
  expect(h.output).toEqual([
    "graph_items: the config is refused: github.orgs, github.teams and always_ask must be lists of text, and model text",
  ]);
});

test("a judge crash records retry and lets the other judge finish before the wake returns", async () => {
  const h = harness({
    answers: {
      [A]: [
        () => {
          throw new Error("judge unavailable");
        },
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(entries().find((e) => e.item === A && e.state === "retry")?.reason).toContain(
    "judge unavailable"
  );
  expect(entries().find((e) => e.item === B && e.state === "final")?.verdict).toBe("close");
});

test("resumed judgements preserve every run and packet and count all costs", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: "not JSON" }), () => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const id = entries()[0]?.id as string;
  const packet = join(state, "packets", id);
  const original = readdirSync(packet);
  writeFileSync(join(packet, "first-attempt.txt"), "first attempt evidence");
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(readFileSync(join(packet, "first-attempt.txt"), "utf8")).toBe("first attempt evidence");
  expect(readdirSync(join(state, "judgements")).length).toBe(2);
  expect(original).toContain("record.md");
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("Judge cost: $0.20 over 2 judge runs");
});

test("a failed needs search is marked unreadable in the second-round packet", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) }),
        (dir) => {
          expect(readFileSync(join(dir, "search-1.md"), "utf8")).toContain("error:");
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  h.deps.dispatchSearch = async () => ({ ok: false, text: "upstream unavailable" });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)?.verdict).toBe("close");
});

test("issues discovered by a needs search are read before the final round", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) }),
        (dir) => {
          expect(readFileSync(join(dir, "dispatch-ACME-3.md"), "utf8")).toContain("Status: todo");
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls).toContain("dispatch read ACME-3");
  expect(entries().at(-1)?.verdict).toBe("close");
});

test("malformed project rows make the wake unreadable instead of hiding known issue keys", async () => {
  const h = harness();
  const get = h.deps.dispatchGet;
  h.deps.dispatchGet = async (path) =>
    path === "/api/v1/projects" ? { status: 200, body: [null] } : get(path);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
  expect(h.judged).toEqual([]);
  expect(wakes().at(-1)?.ok).toBe(false);
});

test("a project row with no default_repo key is a project with no repository, never unreadable", async () => {
  const h = harness({ answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] } });
  const get = h.deps.dispatchGet;
  h.deps.dispatchGet = async (path) =>
    path === "/api/v1/projects"
      ? { status: 200, body: [{ key: "REC" }, { key: "ACME", default_repo: "acme/app" }] }
      : get(path);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(wakes().at(-1)?.ok).toBe(true);
});

test("the report does not count an obsolete verdict while its changed record is in progress", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const latest = entries().at(-1) as GraphEntry;
  writeFileSync(
    join(state, "entries.jsonl"),
    `${readFileSync(join(state, "entries.jsonl"), "utf8")}${JSON.stringify({
      ...latest,
      id: "changed",
      at: "2026-12-10T12:01:00.000Z",
      revision: "f".repeat(64),
      state: "in_progress",
      verdict: null,
      act: null,
    })}\n`
  );
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("0 items judged:");
  expect(h.output.join("\n")).toContain("in progress 1");
  expect(h.output.join("\n")).toContain("## Would ask the owner (0)");
});

test("concurrent judges append complete large JSON lines to the same log", async () => {
  const reasonA = "A".repeat(2_000_000);
  const reasonB = "B".repeat(2_000_000);
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...CLOSE, reason: reasonA }) })],
      [B]: [() => ({ text: fenced({ ...CLOSE, reason: reasonB }) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const finals = byItem(entries().filter((e) => e.state === "final"));
  expect(finals.map((e) => e.reason)).toEqual([reasonA, reasonB]);
});

test("overlapping wakes cannot both reserve the same two judge slots", async () => {
  const first = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const ctx = first.deps.ctx;
  first.deps.ctx = (server) => async (args, options) => {
    entered.resolve();
    await release.promise;
    return ctx(server)(args, options);
  };
  const active = main(["wake", "--config", "c.yaml", "--state", state], first.deps);
  await entered.promise;
  try {
    const second = harness();
    expect(await main(["wake", "--config", "c.yaml", "--state", state], second.deps)).toBe(1);
    expect(second.judged).toEqual([]);
    expect(second.output.join("\n")).toContain("already running");
  } finally {
    release.resolve();
    await active;
  }
});

test("a report with a forbidden judge tool does not claim that no judge wrote", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE), tools: ["write"] })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("Writes: UNKNOWN");
  expect(h.output.join("\n")).not.toContain("Writes: none.");
});

test("the report says the cost is a floor when a model call carried no price", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE), unpriced: 1 })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("1 model calls carried no price, so the cost is a floor");
});

test.each([
  { ...CLOSE, act: null },
  { ...CLOSE, act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] } },
  { ...CLOSE, act: { ...CLOSE.act, evidence: "not an evidence object" } },
  { ...CLOSE, verdict: "link", act: { type: "link", urls: [""] } },
])("a malformed judge act is retried rather than recorded as a final verdict", async (answer) => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(answer) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("the judge's answer is refused"),
  });
});

test("a wake reservation is exclusive across processes and released if its holder dies", async () => {
  const child = Bun.spawn({
    cmd: [
      process.execPath,
      "-e",
      'import { Database } from "bun:sqlite"; const db = new Database(process.argv[1]); db.exec("BEGIN EXCLUSIVE"); console.log("locked"); await Bun.stdin.text();',
      join(state, "wake.sqlite"),
    ],
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  const reader = child.stdout.getReader();
  try {
    const started = await reader.read();
    expect(new TextDecoder().decode(started.value)).toContain("locked");
    const h = harness({ owner: [], waiting: [] });
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
    child.kill("SIGKILL");
    await child.exited;
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  } finally {
    child.kill("SIGKILL");
    await child.exited;
    await reader.cancel();
  }
});

test("needs beyond the advertised search limit retry instead of silently omitting reads", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            needs: {
              search: ["renew contract", "contract tracking", "renewal issue", "contract owner"],
            },
          }),
        }),
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((call) => call.startsWith("dispatch search"))).toEqual([]);
  expect(entries().at(-1)?.reason).toContain("needs");
});

test("a final verdict with unserved needs is retried, including in round two", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) }),
        () => ({ text: fenced({ ...CLOSE, needs: { issues: ["ACME-7"] } }) }),
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("needs"),
  });
});
