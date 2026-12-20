// The shadow runner's test harness: a config, the graph's records, Dispatch, GitHub and a judge,
// each a stand-in, shared by the wake's tests and the report's.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { CtxResult, RunCtx } from "../../graph/ctx.ts";
import { type GraphEntry, parseGraphEntry } from "../../graph/entry.ts";
import { sha256Hex } from "../../graph/frontmatter.ts";
import type { JudgeRun } from "../../graph/judge.ts";
import { recordName, recordSlug } from "../../graph/record-doc.ts";
import type { ShadowDeps } from "../../graph/shadow.ts";
import { DispatchDocuments } from "./dispatch-documents.ts";

export const CONFIG = {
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
export function recordText(path: string, more = "", front = ""): string {
  return `---\ntype: question\ntitle: "About ${path}"\nstatus: open\nowner: unassigned\nwaiting_on:\n  - Ada Lovelace\nquotes:\n  - quote: "Can you decide?"\n    source: slack:C1/1\n    tier: 1\n${front}---\n\nBody of ${path}.\n${more}`;
}

export function openItem(path: string, opened: string, more = ""): Record<string, unknown> {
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
export const RUNNER_SESSION_ID = "01930000-0000-7000-8000-0000000000aa";
const WHOAMI = `Session ${RUNNER_SESSION_ID} acts for ada@example.org: issues you create without an assignee are assigned to ada@example.org.`;

function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

export interface Harness {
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

export function harness(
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

export function fenced(answer: Record<string, unknown>): string {
  return `Reasoning.\n\n\`\`\`json\n${JSON.stringify(answer)}\n\`\`\``;
}

export const CLOSE = {
  verdict: "close",
  act: {
    type: "close",
    status: "answered",
    evidence: { source: "slack:C1/1", quote: "Decided: yes.", tier: 1 },
  },
  evidence: ["slack:C1/1"],
  reason: "The counterparty's later message settles it.",
};

export const ASK = {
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

export const A = "questions/a.md";
export const B = "questions/b.md";

export const RECORD = recordSlug("2026-12-10");
export const RECORD_NAME = recordName("2026-12-10");
export const REFUSED = {
  ok: false,
  text: "EDIT_QUEUE_FULL: too many writes wait for this document",
};

/** The runner's log, `entries.jsonl` of `state`, one entry per line. */
export function readEntries(state: string): GraphEntry[] {
  return readFileSync(join(state, "entries.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => parseGraphEntry(JSON.parse(line)));
}

/** The runner's wake records, `wakes.jsonl` of `state`, one record per line. */
export function readWakes(state: string): Record<string, unknown>[] {
  return readFileSync(join(state, "wakes.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

export function byItem(list: GraphEntry[]): GraphEntry[] {
  return [...list].sort((x, y) => (x.item < y.item ? -1 : x.item > y.item ? 1 : 0));
}
