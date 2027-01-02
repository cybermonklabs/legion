import type { GhGet } from "../../owner-proxy/graph/coverage.ts";
import type { CtxResult, RunCtx } from "../../owner-proxy/graph/ctx.ts";
import type { RecordVersion } from "../../owner-proxy/graph/outcome.ts";
import type { DispatchGet } from "../../owner-proxy/graph/source.ts";
import type { JudgeAnswer } from "../backtest-judge.ts";
import type { PacketDeps } from "../backtest-packet.ts";

export const T0 = "2026-11-10T00:00:00Z";
export const T2 = "2026-11-12T00:00:00Z";

interface Fields {
  status: string;
  sources: string[];
  tracked_by?: string[];
  body?: string;
}

export function recordText(fields: Fields): string {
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

export const ctxStub: RunCtx = async (args) => {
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
  if (pointer === "slack:C1/9") return notFound(pointer);
  return { code: 1, stdout: "", stderr: `no such pointer ${pointer}`, timedOut: false };
};

function notFound(pointer: string): CtxResult {
  return {
    code: 1,
    stdout: JSON.stringify({
      version: 1,
      command: "resolve",
      data: { results: [{ input: pointer, pointer, text: null, error: "not found" }] },
    }),
    stderr: "",
    timedOut: false,
  };
}

interface PacketAsk {
  id: string;
  question: string;
  created_at: string;
  waiting_on_person: string;
  ref: string;
  issue: { key: string };
}

export function dispatchGetWithAsks(items: readonly PacketAsk[], readAt?: string): DispatchGet {
  return async (path) => {
    const url = new URL(path, "https://dispatch.example");
    if (url.pathname === "/api/v2/projects") {
      return { status: 200, body: { items: [{ key: "ACME" }], total: 1, limit: 200, offset: 0 } };
    }
    const query = url.searchParams;
    const asOf = query.get("as_of");
    if (
      url.pathname === "/api/v2/asks" &&
      query.get("project") === "ACME" &&
      query.get("state") === "open" &&
      query.get("sort") === "created_at" &&
      query.get("limit") === "200" &&
      query.get("offset") === "0"
    ) {
      return {
        status: 200,
        body: {
          items,
          total: items.length,
          limit: 200,
          offset: 0,
          count: items.length,
          waiting_on_human: items.length,
          waiting_on_agent: 0,
          as_of: readAt ?? asOf?.replace(/\.000Z$/, "Z") ?? T2,
        },
      };
    }
    if (url.pathname === "/api/v1/asks/open") {
      const asks = items.map(({ issue, ...item }) => ({ ...item, owner: { issue } }));
      const at = readAt ?? asOf;
      return { status: 200, body: at === null ? { asks } : { as_of: at, asks } };
    }
    return { status: 404, body: {} };
  };
}

export const dispatchGetStub = dispatchGetWithAsks([]);

export const ghTimeline: GhGet = async (path) => {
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

export function packetDeps(over: Partial<PacketDeps> = {}): PacketDeps {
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
    owner: { person: "Ada Lovelace", email: "ada@example.org", github: "ada" },
    alwaysAsk: ["a change of a permission boundary"],
    projects: new Set(["ACME"]),
    repoProjects: new Map(),
    ...over,
  };
}

export const OPEN_V1: RecordVersion = {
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
export const CLOSED_V2: RecordVersion = {
  commit: "c2",
  at: T2,
  session: null,
  text: recordText({ status: "answered", sources: ["slack:C1/1", "slack:C1/2"] }),
};

export const ITEM = "questions/a.md";
export const CLOSE_ANSWER = {
  verdict: "close",
  act: {
    type: "close",
    status: "answered",
    evidence: { source: "slack:C1/2", quote: "Merged it myself, done.", tier: 1 },
  },
  evidence: ["slack:C1/2"],
  reason: "Grace merged it.",
};

export function askAnswer(question: string) {
  return {
    verdict: "ask",
    act: {
      type: "ask",
      ask_id: null,
      project: "ACME",
      reused: false,
      tracked_by: null,
      question,
      options: [{ label: "Done", description: "Ada reviews it." }],
      drafts: [],
    },
    evidence: ["slack:C1/1"],
    reason: "Only Ada can review it.",
  };
}

export function judgedAs(json: Record<string, unknown>): JudgeAnswer {
  const verdict =
    typeof json.verdict === "string" ? (json.verdict as JudgeAnswer["verdict"]) : null;
  const text = `Done.\n\n\`\`\`json\n${JSON.stringify(json)}\n\`\`\``;
  return { verdict, text, excluded: null, models: ["acme-model-1"] };
}
