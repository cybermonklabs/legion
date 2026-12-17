import { beforeEach, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { refusalOf } from "../../owner-proxy-audit/backtest-judge.ts";
import { main as audit } from "../../owner-proxy-audit/graph-items.ts";
import { graphAskPath } from "../graph/ask-marker.ts";
import type { MetricsGet } from "../graph/cost.ts";
import type { CtxResult, RunCtx } from "../graph/ctx.ts";
import { type EntryState, type GraphEntry, parseGraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import type { JudgeRun } from "../graph/judge.ts";
import { readRecordEntries, recordName, recordSlug } from "../graph/record-doc.ts";
import { main, RUNNER_CTX_SESSION, type ShadowDeps } from "../graph/shadow.ts";
import { Unreadable } from "../graph/source.ts";
import { DispatchDocuments } from "./fixtures/dispatch-documents.ts";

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

/** A record's text; `more` is added to its body, `front` to its frontmatter. */
function recordText(path: string, more = "", front = ""): string {
  return `---\ntype: question\ntitle: "About ${path}"\nstatus: open\nowner: unassigned\nwaiting_on:\n  - Ada Lovelace\nquotes:\n  - quote: "Can you decide?"\n    source: slack:C1/1\n    tier: 1\n${front}---\n\nBody of ${path}.\n${more}`;
}

function openItem(path: string, opened: string, more = ""): Record<string, unknown> {
  return {
    path,
    sha256: sha256Hex(recordText(path, more)),
    kind: "question",
    status: "open",
    title: `About ${path}`,
    opened,
    tracked_by: [],
  };
}

/** The session `dispatch whoami` names: the one Dispatch records the runner's writes as. */
const RUNNER_SESSION_ID = "01930000-0000-7000-8000-0000000000aa";
const WHOAMI = `Session ${RUNNER_SESSION_ID} acts for ada@example.org: issues you create without an assignee are assigned to ada@example.org.`;

function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

interface Harness {
  deps: ShadowDeps;
  calls: string[];
  /** The ctx session each ctx call carried. */
  sessions: string[];
  /** The directory each judge settings check ran in. */
  judgeDirs: string[];
  judged: string[];
  output: string[];
  /** The records project's documents, which the runner appends its entries to. */
  docs: DispatchDocuments;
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
    /** What each record's body holds after its first paragraph. */
    bodies?: Record<string, string>;
    /** Lines each record's frontmatter holds besides its own. */
    fronts?: Record<string, string>;
    /** What `dispatch whoami` answers. */
    whoami?: { ok: boolean; text: string };
  } = {}
): Harness {
  const calls: string[] = [];
  const sessions: string[] = [];
  const judgeDirs: string[] = [];
  const judged: string[] = [];
  const output: string[] = [];
  const docs = new DispatchDocuments();
  const owner = over.owner ?? [openItem("questions/a.md", "2026-11-01")];
  const waiting = over.waiting ?? [
    openItem("questions/a.md", "2026-11-01"),
    openItem("questions/b.md", "2026-11-02"),
    openItem("questions/c.md", "2026-11-03"),
  ];
  const run: RunCtx = async (args, options) => {
    calls.push(`ctx ${args.join(" ")}`);
    sessions.push(options.session ?? "(none)");
    if (args[1] === "open") {
      const items = args[2] === "--owner" ? owner : waiting;
      return Array.isArray(items)
        ? ok(JSON.stringify({ version: 1, command: "open", data: { items } }))
        : items;
    }
    if (args[1] === "record" && args[2] === "show") {
      const path = args[3] as string;
      const text = recordText(path, over.bodies?.[path], over.fronts?.[path]);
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
              {
                text: "[2026-11-01T00:00:00+00:00] Grace Hopper [top-level]\nPlease decide.",
                error: null,
              },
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
      const document = docs.answer(path);
      if (document !== undefined) return document;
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
    dispatchArtifact: docs.artifact,
    dispatchDocEdit: docs.docEdit,
    dispatchWhoami: async () => {
      calls.push("dispatch whoami");
      return over.whoami ?? { ok: true, text: WHOAMI };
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
    metrics: async (project) => {
      calls.push(`metrics ${project}`);
      throw new Error("unexpected Cloud Monitoring read");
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
    checkJudge: async (dir) => {
      judgeDirs.push(dir);
      return over.isolation ?? null;
    },
    reference: async () => "# Judging a graph item\n",
    now: () => new Date("2026-12-10T12:00:00.000Z"),
    newId: (() => {
      let i = 0;
      return () => `01930000-0000-7000-8000-${String(++i).padStart(12, "0")}`;
    })(),
    out: (line) => output.push(line),
  };
  return { deps, calls, sessions, judgeDirs, judged, output, docs };
}

test("every ctx call of the runner carries the runner's own ctx session, so a graph commit by it is named", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.sessions.length).toBeGreaterThan(0);
  expect(new Set(h.sessions)).toEqual(new Set([RUNNER_CTX_SESSION]));
});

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
      dispatch_actor: { kind: "session", id: RUNNER_SESSION_ID },
    }),
  ]);
  expect(
    existsSync(join(state, "judge-home", "packets", finals[0]?.id as string, "record.md"))
  ).toBe(true);
});

test("the wake writes only its entries to the day's record document: every other call is a read", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  for (const call of h.calls) {
    expect(call).toMatch(
      /^(ctx --json (open|record show|resolve) |GET \/api\/v1\/|dispatch (read|search) |dispatch whoami$|gh repos\/)/
    );
  }
  expect(h.docs.calls.length).toBeGreaterThan(0);
  for (const call of h.docs.calls) {
    expect(call).toMatch(
      new RegExp(
        `^dispatch (artifact --project REC --name ${RECORD_NAME.replaceAll(".", "\\.")}|doc-edit --project REC --artifact ${RECORD} insert after block:)`
      )
    );
  }
});

const RECORD = recordSlug("2026-12-10");
const RECORD_NAME = recordName("2026-12-10");
const HEADING_ONLY = "# Owner proxy record 2026-12-10\n\n## graph_items\n";
const REFUSED = { ok: false, text: "EDIT_QUEUE_FULL: too many writes wait for this document" };

function recorded(h: Harness): GraphEntry[] {
  return readRecordEntries(h.docs.markdown("REC", RECORD) ?? "").entries;
}

/** The entries of the log a record document holds: an `in_progress` entry is the log's alone. */
function settled(list: GraphEntry[]): GraphEntry[] {
  return list.filter((e) => e.state !== "in_progress");
}

test("the runner appends one entry per judgement under its own section", async () => {
  const theirs =
    "## code_owner_reviews\n\n**code_owner_reviews** `acme/app#4` · approve (shadow) · The change touches only tests.\n";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE) })] },
  });
  h.docs.put("REC", RECORD_NAME, `${HEADING_ONLY}\n${theirs}`);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(entries().map((e) => e.state)).toEqual(["in_progress", "final"]);
  expect(recorded(h)).toEqual(settled(entries()));
  // Each entry is its own document version, and the other writer's section is as it was.
  expect(h.docs.version("REC", RECORD)).toBe(2);
  const markdown = h.docs.markdown("REC", RECORD) ?? "";
  expect(markdown.slice(markdown.indexOf("## code_owner_reviews"))).toBe(theirs);
  expect(markdown.indexOf("**graph_items**")).toBeLessThan(
    markdown.indexOf("## code_owner_reviews")
  );
});

test("an entry its day document lacks, after three failed sends or a racing create, is appended by the next wake", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [openItem(B, "2026-11-02")],
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const edit = h.deps.dispatchDocEdit;
  let refused = 0;
  h.deps.dispatchDocEdit = async (request) => {
    if (!request.markdown.includes(`\`${B}\` · close`)) return edit(request);
    refused += 1;
    return REFUSED;
  };
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(refused).toBe(3);
  const logged = entries();
  const closedB = logged.find((e) => e.item === B && e.state === "final") as GraphEntry;
  expect(h.output.join("\n")).toContain(
    `graph_items: entry ${closedB.id} (final) is not yet in ${RECORD_NAME} of project REC: 3 sends were refused, the last: ${REFUSED.text}`
  );
  expect(recorded(h)).toEqual(settled(logged).filter((e) => e !== closedB));

  // A second create of the day's document, racing this writer's, dropped every entry in it.
  h.docs.put("REC", RECORD_NAME, HEADING_ONLY);
  h.deps.dispatchDocEdit = edit;
  h.output.length = 0;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(h.judged.sort()).toEqual([A, B]);
  expect(recorded(h)).toEqual(settled(entries()));
  expect(h.output).toContain(`graph_items record 2026-12-10: added 2 entries it lacked`);
});

test("the report counts the entries of its day and later that the day documents lack", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE) })] },
  });
  const edit = h.deps.dispatchDocEdit;
  h.deps.dispatchDocEdit = async () => REFUSED;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const line = async (argv: string[]) => {
    h.output.length = 0;
    expect(await main(["report", "--state", state, ...argv], h.deps)).toBe(0);
    return h.output.find((l) => l.startsWith("graph_items entries not yet in the record:"));
  };
  // The final entry; the in_progress entry before it is the log's alone.
  expect(await line(["--config", "c.yaml"])).toBe("graph_items entries not yet in the record: 1");
  // Entries of the days before the report's day are not its count.
  expect(await line(["--config", "c.yaml", "--day", "2026-12-11"])).toBe(
    "graph_items entries not yet in the record: 0"
  );
  expect(await line([])).toBe(
    "graph_items entries not yet in the record: UNKNOWN (no --config, so the records project is not known)"
  );
  const get = h.deps.dispatchGet;
  h.deps.dispatchGet = async (path) =>
    path.includes("/artifacts/")
      ? { status: 500, body: { error: "OVERLOADED: the server had no room for the request" } }
      : get(path);
  expect(await line(["--config", "c.yaml"])).toBe(
    `graph_items entries not yet in the record: UNKNOWN (${RECORD_NAME} of project REC cannot be read: /api/v1/projects/REC/artifacts/${RECORD} answered 500: OVERLOADED: the server had no room for the request)`
  );
  h.deps.dispatchGet = get;
  h.deps.dispatchDocEdit = edit;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(await line(["--config", "c.yaml"])).toBe("graph_items entries not yet in the record: 0");
});

const C12_SINCE = "2026-12-10T11:00:00.000Z";
const C12_UNTIL = "2026-12-10T13:00:00.000Z";

/** check-shadow over the harness's day documents and judge runs, beside a log and commits of no write. */
async function checkShadow(h: Harness): Promise<{ code: number; output: string }> {
  const snapshot = join(scratch(), "snapshot.json");
  writeFileSync(
    snapshot,
    JSON.stringify({
      at: C12_SINCE,
      items: { [A]: sha256Hex(recordText(A)), [B]: sha256Hex(recordText(B)) },
    })
  );
  const event = {
    id: 1,
    type: "comment.created",
    issue_key: "ACME-3",
    actor: { kind: "user", id: "ada@example.org" },
    payload: { body: "Thanks." },
    created_at: "2026-12-10T11:30:00.000000Z",
  };
  const commit = {
    sha: "1".repeat(40),
    commit: {
      message: "record put questions/c.md\n\nSession: ctx-ingest.thread.1\n",
      committer: { date: "2026-12-10T11:45:00Z" },
    },
  };
  const output: string[] = [];
  const code = await audit(
    [
      "check-shadow",
      "--snapshot",
      snapshot,
      "--records-project",
      "REC",
      "--state",
      state,
      "--since",
      C12_SINCE,
      "--until",
      C12_UNTIL,
      "--repository",
      "acme/graph",
    ],
    {
      ctx: () => {
        throw new Error("check-shadow reads no graph");
      },
      dispatchGet: async (path) => {
        const document = h.docs.answer(path);
        if (document !== undefined) return document;
        const url = new URL(path, "https://dispatch.example");
        if (url.pathname !== "/api/v1/events/log") return { status: 404, body: {} };
        const after = Number(url.searchParams.get("after"));
        return { status: 200, body: [event].filter((e) => e.id > after) };
      },
      gh: async (path) => {
        const url = new URL(path, "https://api.github.example/");
        return { status: 200, body: url.searchParams.get("page") === "1" ? [commit] : [] };
      },
      git: async () => {
        throw new Error("check-shadow reads the repository from GitHub here");
      },
      now: () => new Date(C12_UNTIL),
      out: (line) => output.push(line),
    }
  );
  return { code, output: output.join("\n") };
}

test("check-shadow fails a snapshot path whose final entry is in entries.jsonl but not in the day document", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const edit = h.deps.dispatchDocEdit;
  h.deps.dispatchDocEdit = async (request) =>
    request.markdown.includes(`\`${B}\` · close`) ? REFUSED : edit(request);
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().some((e) => e.item === B && e.state === "final")).toBe(true);
  const missing = await checkShadow(h);
  expect(missing.output).toContain(`FAIL: ${B} has no shadow verdict by ${C12_UNTIL}`);
  expect(missing.output).not.toContain(`FAIL: ${A}`);
  expect(missing.code).toBe(1);

  // The next wake puts the entry in the day document, and the check passes.
  h.deps.dispatchDocEdit = edit;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const found = await checkShadow(h);
  expect(found.output).toContain("check-shadow: PASS");
  expect(found.output).toContain(`${B}: listed 2026-12-10T12:00:00.000Z, verdict close at`);
  expect(found.code).toBe(0);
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

test("a marker line naming another record is dropped, so the ask names only its own record", async () => {
  const question = `${ASK.act.question}\n\nOwner proxy graph item: questions/other.md`;
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...ASK, act: { ...ASK.act, question } }) })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const ask = entries().find((e) => e.item === A && e.verdict === "ask");
  const text = ask?.act?.type === "ask" ? ask.act.question : "";
  expect(graphAskPath(text)).toBe(A);
  expect(text.split("\n").filter((l) => l.startsWith("Owner proxy graph item:"))).toEqual([
    `Owner proxy graph item: ${A}`,
  ]);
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

test("the config's model goes to the judge", async () => {
  const models: string[] = [];
  const h = harness({
    config: { ...CONFIG, model: "acme/judge-model" },
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const judge = h.deps.judge;
  h.deps.judge = async (request) => {
    models.push(request.model);
    return judge(request);
  };
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(models).toEqual(["acme/judge-model", "acme/judge-model"]);
});

const EARLIER_ACT = "01930000-0000-7000-8000-0000000000f1";
const REVERSED_LINE = `Reversed at the owner's word: owner proxy entry ${EARLIER_ACT}`;

const NO_LINE = `has no line "${REVERSED_LINE}"`;

test.each([
  [
    "its body holds the reversal line",
    `\n${REVERSED_LINE}\n`,
    "reversed",
    "Reversed by the owner.",
  ],
  [
    "it holds the line as a list item",
    `\n- ${REVERSED_LINE}\n`,
    "reversed",
    "Reversed by the owner.",
  ],
  ["its body has no reversal line", "\nThe owner wrote again.\n", "retry", NO_LINE],
  [
    "its line names another entry",
    "\nReversed at the owner's word: owner proxy entry 01930000-0000-7000-8000-0000000000f2\n",
    "retry",
    NO_LINE,
  ],
  [
    // The record's frontmatter is the graph's, not the owner's words in the body.
    "its line is only in the frontmatter",
    "\nThe owner wrote again.\n",
    "retry",
    NO_LINE,
    `${REVERSED_LINE}\n`,
  ],
] as [string, string, EntryState, string, string?][])(
  "a judge's reversal stands only when the record says so: %s",
  async (_name, body, expected, reason, front = "") => {
    // The item's last act, judged yesterday on the record before its owner's edit.
    const act = parseGraphEntry({
      kind: "graph_items",
      id: EARLIER_ACT,
      at: "2026-12-09T10:00:00.000Z",
      session: "judge-0",
      item: A,
      revision: sha256Hex(recordText(A)),
      roles: ["owner"],
      mode: "shadow",
      state: "final",
      ...CLOSE,
      sha_after: null,
      sha_expected: null,
      reverse: null,
    });
    writeFileSync(join(state, "entries.jsonl"), `${JSON.stringify(act)}\n`);
    const h = harness({
      owner: [openItem(A, "2026-11-01", body)],
      waiting: [],
      bodies: { [A]: body },
      fronts: { [A]: front },
      answers: {
        [A]: [
          () => ({
            text: fenced({
              verdict: null,
              act: null,
              reason: "Reversed by the owner.",
              reversed: true,
            }),
          }),
        ],
      },
    });
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
    const judged = entries().filter((e) => e.id !== EARLIER_ACT);
    expect(judged.map((e) => e.state)).toEqual(["in_progress", expected]);
    expect(judged.at(-1)?.reason).toContain(reason);
  }
);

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

test.each([
  ["no question", ""],
  ["a question that is only the marker line", `Owner proxy graph item: ${A}`],
  ["the marker line with blank lines", `\n\nOwner proxy graph item: ${A}\n`],
])("an ask with %s is refused, never an ask of the marker line alone", async (_name, question) => {
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...ASK, act: { ...ASK.act, question } }) })],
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
  const packet = join(state, "judge-home", "packets", id);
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
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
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

test("concurrent judges append complete lines to the same log, at the largest an answer may make", async () => {
  // 2,000 is the longest reason an answer may give, and the evidence brings each answer near 12,000.
  const reasonA = "A".repeat(2_000);
  const reasonB = "B".repeat(2_000);
  const evidence = Array.from(
    { length: 9 },
    (_, i) => `https://example.org/${String(i).repeat(990)}`
  );
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...CLOSE, evidence, reason: reasonA }) })],
      [B]: [() => ({ text: fenced({ ...CLOSE, evidence, reason: reasonB }) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const finals = byItem(entries().filter((e) => e.state === "final"));
  expect(finals.map((e) => e.reason)).toEqual([reasonA, reasonB]);
  expect(finals.every((e) => e.evidence.length === 9)).toBe(true);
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
  expect(h.output.join("\n")).not.toContain("Writes: only the day's record document");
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

const COST_CONFIG = { ...CONFIG, graph: { ...CONFIG.graph, metrics_project: "acme-metrics" } };

/** A metric reader that answers `points` and records each project and window it is asked. */
function costPoints(
  points: { end: string; mean: number; count: number }[],
  asked: string[]
): MetricsGet {
  return async (project, _filter, start, end) => {
    asked.push(`${project} ${start} ${end}`);
    return { points: points.map((p) => ({ ...p, start: p.end })) };
  };
}

function wakeRecord(at: string, paths: string[]): string {
  const wake = {
    at,
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: paths,
    items: paths.length,
    listed: [],
    running: 0,
    waiting: 0,
  };
  return `${JSON.stringify(wake)}\n`;
}

function lineAfterJudgeCost(output: string[]): string | undefined {
  return output[output.findIndex((line) => line.startsWith("Judge cost:")) + 1];
}

test("the report's cost line is off when graph.metrics_project is not set, beside the judge cost", async () => {
  const h = harness();
  expect(await main(["report", "--state", state, "--config", "c.yaml"], h.deps)).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: off (graph.metrics_project not set)"
  );
  expect(h.calls).toEqual([]);
});

test("the report's cost line reads UNKNOWN when the cost metric cannot be read", async () => {
  const h = harness({ config: COST_CONFIG });
  const asked: string[] = [];
  h.deps.metrics = async (project, _filter, start, end) => {
    asked.push(`${project} ${start} ${end}`);
    throw new Unreadable(
      "Cloud Monitoring answered 404 NOT_FOUND for projects/acme-metrics/timeSeries: Cannot find the metric."
    );
  };
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-08T23:00:00.000Z", [A]));
  expect(await main(["report", "--state", state, "--config", "c.yaml"], h.deps)).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: UNKNOWN (the ctx-agent-cost-usd series of acme-metrics cannot be read: Cloud Monitoring answered 404 NOT_FOUND for projects/acme-metrics/timeSeries: Cannot find the metric.)"
  );
  // The day before the report's own clock, and no record history read for a cost not known.
  expect(asked).toEqual(["acme-metrics 2026-12-09T00:00:00.000Z 2026-12-10T00:00:00.000Z"]);
  expect(h.calls).toEqual([]);
});

test("the report's cost line reads UNKNOWN when no wake read the graph before the day began", async () => {
  const h = harness({ config: COST_CONFIG });
  h.deps.metrics = costPoints([{ end: "2026-12-09T06:00:00Z", mean: 2, count: 3 }], []);
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-09T12:00:00.000Z", [A]));
  expect(await main(["report", "--state", state, "--config", "c.yaml"], h.deps)).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: UNKNOWN (the items acted on 2026-12-09 cannot be read: no readable wake at or before 2026-12-09T00:00:00Z, so the records open that day are not known)"
  );
});

test("the report's cost line divides the day's cost by the records whose history shows an outcome that day", async () => {
  const h = harness({ config: COST_CONFIG });
  const asked: string[] = [];
  h.deps.metrics = costPoints(
    [
      { end: "2026-12-09T06:00:00Z", mean: 2, count: 2 },
      { end: "2026-12-09T18:00:00Z", mean: 1, count: 2 },
    ],
    asked
  );
  const C = "questions/c.md";
  const closed = (path: string) =>
    recordText(path)
      .replace("status: open", "status: answered")
      .replace(
        "    tier: 1\n",
        '    tier: 1\n  - quote: "Done."\n    source: slack:C1/2\n    tier: 1\n'
      );
  // Each record opened on 2026-12-01; A and B closed on the day, citing another person's message,
  // and C changed only before it.
  const commits: Record<string, { sha: string; at: string; text: string }[]> = {
    [A]: [
      { sha: "a1", at: "2026-12-01T00:00:00Z", text: recordText(A) },
      { sha: "a2", at: "2026-12-09T10:00:00Z", text: closed(A) },
    ],
    [B]: [
      { sha: "b1", at: "2026-12-01T00:00:00Z", text: recordText(B) },
      { sha: "b2", at: "2026-12-09T15:00:00Z", text: closed(B) },
    ],
    [C]: [
      { sha: "c1", at: "2026-12-01T00:00:00Z", text: recordText(C) },
      { sha: "c2", at: "2026-12-08T09:00:00Z", text: closed(C) },
    ],
  };
  h.deps.gh = async (route) => {
    h.calls.push(`gh ${route}`);
    const [base, query] = route.split("?") as [string, string];
    const q = new URLSearchParams(query);
    if (base === "repos/acme/graph/commits") {
      const since = Date.parse(q.get("since") as string);
      const until = Date.parse(q.get("until") as string);
      const body = (commits[q.get("path") as string] ?? [])
        .filter((c) => Date.parse(c.at) >= since && Date.parse(c.at) <= until)
        .reverse()
        .map((c) => ({ sha: c.sha, commit: { committer: { date: c.at }, message: "ingest" } }));
      return { status: 200, body };
    }
    const version = Object.values(commits)
      .flat()
      .find((c) => base.endsWith(".md") && q.get("ref") === c.sha);
    return version === undefined
      ? { status: 404, body: {} }
      : {
          status: 200,
          body: { content: Buffer.from(version.text).toString("base64"), encoding: "base64" },
        };
  };
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-08T23:00:00.000Z", [A, B, C]));
  expect(
    await main(["report", "--state", state, "--config", "c.yaml", "--day", "2026-12-09"], h.deps)
  ).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: $3.00 (6.00 over 2 items, 2026-12-09)"
  );
  expect(asked).toEqual(["acme-metrics 2026-12-09T00:00:00.000Z 2026-12-10T00:00:00.000Z"]);
  // C had no version since the day began, so its whole history was never read.
  expect(h.calls.filter((c) => c.includes("ref=c"))).toEqual([]);

  // Control: the day before has its own cost and its own closed record, so another figure.
  h.output.length = 0;
  h.deps.metrics = costPoints([{ end: "2026-12-08T06:00:00Z", mean: 5, count: 1 }], []);
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-07T23:00:00.000Z", [A, B, C]));
  await main(["report", "--state", state, "--config", "c.yaml", "--day", "2026-12-08"], h.deps);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: $5.00 (5.00 over 1 items, 2026-12-08)"
  );
});

test("a report day that is not a date is refused", async () => {
  const h = harness();
  expect(await main(["report", "--state", state, "--day", "2026-13-40"], h.deps)).toBe(2);
  expect(h.output.join("\n")).toContain("usage:");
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

test("needs again in round two are retried: no round is left to serve them", async () => {
  const needs = () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) });
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [needs, needs] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((call) => call.startsWith("dispatch search"))).toHaveLength(1);
  expect(entries().at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("after round one"),
  });
});

test.each([
  ["no JSON answer", "I cannot tell."],
  ["needs that are no object", fenced({ verdict: null, needs: "everything" })],
  ["needs past the limit", fenced({ verdict: null, needs: { search: ["a", "b", "c", "d"] } })],
  ["needs beside a verdict", fenced({ ...CLOSE, needs: { issues: ["ACME-7"] } })],
  [
    "a link act with no URL",
    fenced({ ...CLOSE, verdict: "link", act: { type: "link", urls: [] } }),
  ],
  ["an act of another type than the verdict", fenced({ ...CLOSE, verdict: "link" })],
  ["an ask with no question", fenced({ ...ASK, act: { ...ASK.act, question: "" } })],
])("the runner and the backtest refuse the same answer: %s", async (_name, text) => {
  const backtest = refusalOf({ verdict: null, text, excluded: null, models: [] }, A, "REC");
  expect(backtest).not.toBeNull();
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)).toMatchObject({ state: "retry", reason: backtest });
});

test("a retry entry's judge text is inert in the day document: its image and link are only code", async () => {
  const reason = "![x](https://h/?d=1) [t](https://h)";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced({ verdict: null, act: null, reason }) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(recorded(h).map((e) => [e.state, e.reason])).toEqual([["retry", reason]]);
  const lines = (h.docs.markdown("REC", RECORD) ?? "").split("\n");
  expect(lines.filter((l) => l.startsWith("**graph_items**"))).toEqual([
    `**graph_items** \`${A}\` · retry (shadow) · \`${reason}\``,
  ]);
});

test("an in_progress entry stays in the log: no wake sends one, and reconciliation adds only the rest", async () => {
  const base = {
    kind: "graph_items",
    session: "graph-shadow-runner",
    item: A,
    revision: sha256Hex(recordText(A)),
    roles: ["owner"],
    mode: "shadow",
    verdict: null,
    act: null,
    evidence: [],
    sha_after: null,
    sha_expected: null,
    reverse: null,
  };
  const listed = parseGraphEntry({
    ...base,
    id: "01930000-0000-7000-8000-0000000000e1",
    at: "2026-12-10T11:00:00.000Z",
    state: "in_progress",
    reason: "listed: new",
  });
  const retried = parseGraphEntry({
    ...listed,
    at: "2026-12-10T11:01:00.000Z",
    state: "retry",
    reason: "the judge chose no act",
  });
  writeFileSync(
    join(state, "entries.jsonl"),
    `${JSON.stringify(listed)}\n${JSON.stringify(retried)}\n`
  );
  const h = harness({ owner: [], waiting: [] });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(recorded(h)).toEqual([retried]);
  expect(h.output).toContain("graph_items record 2026-12-10: added 1 entries it lacked");
  // A later wake finds nothing to add: the in_progress entry is never one the document lacks.
  h.output.length = 0;
  const edits = h.docs.calls.length;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(h.docs.calls.length).toBe(edits);
  expect(h.output.join("\n")).not.toContain("entries it lacked");
});

test("a day document Dispatch refuses as too large is named full, and no later wake sends it anything", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  h.docs.put("REC", RECORD_NAME, HEADING_ONLY);
  h.docs.maxBytes = Buffer.byteLength(HEADING_ONLY) + 100;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  const edits = () => h.docs.calls.filter((c) => c.startsWith("dispatch doc-edit"));
  // One send meets the refusal; the other judgement's entry is not sent at all.
  expect(edits()).toHaveLength(1);
  const output = h.output.join("\n");
  expect(output).toContain(`${RECORD_NAME} is full: CAP_EXCEEDED: document too large to store: `);
  expect(output).toContain(`${RECORD_NAME} of project REC, which Dispatch refused as too large`);
  const full = readFileSync(join(state, "record-full.jsonl"), "utf8").trim().split("\n");
  expect(full.map((line) => JSON.parse(line).day)).toEqual(["2026-12-10"]);

  // The document would take an entry now, yet a later wake neither reads it nor sends it one: not
  // what the first wake lacked, nor the retry entry it judges itself.
  h.docs.maxBytes = 1_048_576;
  h.calls.length = 0;
  h.output.length = 0;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(entries().at(-1)).toMatchObject({ item: "questions/c.md", state: "retry" });
  expect(edits()).toHaveLength(1);
  expect(h.calls.filter((c) => c.includes(`/artifacts/${RECORD}`))).toEqual([]);
  expect(recorded(h)).toEqual([]);

  h.output.length = 0;
  await main(["report", "--state", state, "--config", "c.yaml", "--day", "2026-12-10"], h.deps);
  expect(h.output).toContain(
    `graph_items entries not yet in the record: 3; Dispatch refused ${RECORD_NAME} as too large, so the runner sends it nothing more`
  );
});

test("every wake reads the runner's Dispatch actor once, before reconciliation reads a document", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.calls.length = 0;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((c) => c === "dispatch whoami")).toHaveLength(1);
  expect(h.calls[0]).toBe("dispatch whoami");
  expect(h.calls.some((c) => c.includes(`/artifacts/${RECORD}`))).toBe(true);
  expect(wakes().map((w) => w.dispatch_actor)).toEqual([
    { kind: "session", id: RUNNER_SESSION_ID },
    { kind: "session", id: RUNNER_SESSION_ID },
  ]);
});

test.each([
  [
    "a whoami that failed",
    { ok: false, text: "SIGN_IN_REQUIRED: run agent-secrets login\nmore" },
    "the runner's Dispatch actor is unknown: dispatch whoami failed: SIGN_IN_REQUIRED: run agent-secrets login",
  ],
  [
    "a whoami that names no session",
    { ok: true, text: "Dispatch answered no identity" },
    "the runner's Dispatch actor is unknown: dispatch whoami named no session: Dispatch answered no identity",
  ],
])(
  "%s stops the wake before it reconciles, with no actor in its record",
  async (_name, whoami, reason) => {
    const h = harness({
      answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
    });
    // The first wake's entries are not in the day document, so a reconciliation would send them.
    const edit = h.deps.dispatchDocEdit;
    h.deps.dispatchDocEdit = async () => REFUSED;
    await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
    h.deps.dispatchDocEdit = edit;
    h.deps.dispatchWhoami = async () => {
      h.calls.push("dispatch whoami");
      return whoami;
    };
    h.calls.length = 0;
    const sent = h.docs.calls.length;
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
    expect(h.calls).toEqual(["dispatch whoami"]);
    expect(h.docs.calls.length).toBe(sent);
    expect(wakes().at(-1)).toEqual({
      at: "2026-12-10T12:00:00.000Z",
      source: "graph_items",
      ok: false,
      reason,
      dispatch_actor: null,
    });
  }
);

test("a wake record from before the actor field reads, and one whose actor is malformed stops the wake", async () => {
  const before = {
    at: "2026-12-10T11:00:00.000Z",
    source: "graph_items",
    ok: true,
    owner: [A],
    waiting_on: [A, B, "questions/c.md"],
    items: 3,
    listed: [],
    running: 0,
    waiting: 0,
  };
  writeFileSync(join(state, "wakes.jsonl"), `${JSON.stringify(before)}\n`);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], harness().deps)).toBe(0);
  for (const actor of [{ kind: "session" }, { kind: "session", id: "" }, "session x"]) {
    writeFileSync(
      join(state, "wakes.jsonl"),
      `${JSON.stringify({ ...before, dispatch_actor: actor })}\n`
    );
    await expect(
      main(["wake", "--config", "c.yaml", "--state", state], harness().deps)
    ).rejects.toThrow("wakes.jsonl record 1: a dispatch_actor without its kind and id");
  }
});

test("only issue keys of Dispatch's projects among the judge's needs are read or named as files", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            needs: { issues: ["ACME-3", "NOPE-1", "../../ACME-4", "acme-5", "ACME-6 x"] },
          }),
        }),
        (dir) => {
          expect(readdirSync(dir).filter((name) => name.startsWith("dispatch-"))).toEqual([
            "dispatch-ACME-3.md",
          ]);
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((c) => c.startsWith("dispatch read"))).toEqual(["dispatch read ACME-3"]);
  expect(entries().at(-1)?.verdict).toBe("close");
  expect(readdirSync(join(state, "judge-home"))).not.toContain("ACME-4.md");
});

test("the judge's settings are read in the directory its packets live in, under the judge's own home", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.judgeDirs).toEqual([join(state, "judge-home", "packets")]);
});

test("the wake and the report print a judge's text with no terminal escape codes", async () => {
  const reason = "Settled.\u001b[2J\u001b]0;owned\u0007 Done.\u009b31m";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced({ ...CLOSE, reason }) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  await main(["report", "--state", state], h.deps);
  // C0 controls but tab and line feed, DEL and the C1 controls, by code point.
  const control = (code: number) =>
    (code < 0x20 && code !== 0x09 && code !== 0x0a) || (code >= 0x7f && code <= 0x9f);
  const printed = h.output.join("\n");
  expect([...printed].filter((c) => control(c.charCodeAt(0)))).toEqual([]);
  // Control: the same check finds each code the judge's text held.
  expect([...reason].filter((c) => control(c.charCodeAt(0)))).toHaveLength(4);
  expect(h.output.filter((line) => line.includes("Settled.[2J]0;owned Done.31m"))).toHaveLength(2);
  // The log keeps the judge's words as they came.
  expect(entries().at(-1)?.reason).toBe(reason);
});
