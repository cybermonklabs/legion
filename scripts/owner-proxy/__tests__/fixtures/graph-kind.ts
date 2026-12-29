import type {
  CtxResult,
  RunCtx,
} from "../../../../skills/owner-proxy/scripts/kinds/graph-items/ctx.ts";
import {
  type GraphEntry,
  parseGraphEntry,
} from "../../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import type { GraphWorkItem } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/listing.ts";
import type { PacketDeps } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/packet.ts";
import type { GraphConfig } from "../../../../skills/owner-proxy/scripts/lib/graph-config.ts";
import type { JudgeRun } from "../../../../skills/owner-proxy/scripts/lib/graph-judge.ts";

export const A = "questions/a.md";
export const B = "questions/b.md";
export const NOW = new Date("2026-12-10T12:00:00.000Z");
export const HOUR_MS = 3_600_000;

export function config(over: Partial<GraphConfig> = {}): GraphConfig {
  return {
    mode: "shadow",
    declared: true,
    person: "Ada Lovelace",
    server: "http://ctx.example.ts.net",
    repository: "acme/graph",
    recordsProject: "REC",
    ownerEmail: "ada@example.org",
    ownerGithub: "ada",
    verdictDueMs: 24 * HOUR_MS,
    metricsProject: "",
    ...over,
  };
}

export function recordText(path: string, more = "", front = ""): string {
  return `---\ntype: question\ntitle: "About ${path}"\nstatus: open\nowner: unassigned\nwaiting_on:\n  - Ada Lovelace\nquotes:\n  - quote: "Can you decide?"\n    source: slack:C1/1\n    tier: 1\n${front}---\n\nBody of ${path}.\n${more}`;
}

export function openItem(path: string, opened: string): Record<string, unknown> {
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

export function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

export interface CtxStub {
  owner?: Record<string, unknown>[] | CtxResult;
  waiting?: Record<string, unknown>[] | CtxResult;
  bodies?: Record<string, string>;
  fronts?: Record<string, string>;
  status?: Record<string, string>;
  show?: CtxResult;
}

export function graphCtx(stub: CtxStub, calls: string[]): RunCtx {
  return async (args) => {
    calls.push(`ctx ${args.join(" ")}`);
    if (args[1] === "open") {
      const items = args[2] === "--owner" ? (stub.owner ?? []) : (stub.waiting ?? []);
      return Array.isArray(items)
        ? ok(JSON.stringify({ version: 1, command: "open", data: { items } }))
        : items;
    }
    if (args[1] === "record" && args[2] === "show") {
      if (stub.show !== undefined) return stub.show;
      const path = args[3] as string;
      const text = recordText(path, stub.bodies?.[path], stub.fronts?.[path]);
      const status = stub.status?.[path] ?? "open";
      return ok(
        JSON.stringify({
          version: 1,
          command: "record show",
          data: { path, sha256: sha256Hex(text), text, frontmatter: { status } },
        })
      );
    }
    if (args[1] === "resolve") {
      const results = [
        {
          text: "[2026-11-01T00:00:00+00:00] Grace Hopper [top-level]\nPlease decide.",
          error: null,
        },
      ];
      return ok(JSON.stringify({ version: 1, command: "resolve", data: { results } }));
    }
    throw new Error(`unexpected ctx ${args.join(" ")}`);
  };
}

export function packetDeps(run: RunCtx, calls: string[]): PacketDeps {
  return {
    run,
    dispatchRead: async (key) => {
      calls.push(`dispatch read ${key}`);
      return {
        ok: true,
        text: `Key: ${key}\nLink: https://dispatch.example/issues/${key}\nStatus: todo`,
      };
    },
    dispatchGet: async (path) => {
      calls.push(`GET ${path}`);
      if (path.startsWith("/api/v1/asks/open")) return { status: 200, body: { asks: [] } };
      return { status: 404, body: {} };
    },
    gh: async (path) => {
      calls.push(`gh ${path}`);
      return { status: 404, body: {} };
    },
    coverage: async () => {
      throw new Error("unexpected coverage read");
    },
    projects: new Set(["REC", "ACME"]),
    repoProjects: new Map([["acme/app", "ACME"]]),
    recordsProject: "REC",
    owner: { person: "Ada Lovelace", email: "ada@example.org", github: "ada" },
    alwaysAsk: [],
  };
}

export function entry(over: Partial<GraphEntry> = {}): GraphEntry {
  return parseGraphEntry({
    kind: "graph_items",
    id: "01930000-0000-7000-8000-000000000001",
    at: NOW.toISOString(),
    session: "01930000-0000-7000-8000-0000000000ff",
    item: A,
    revision: sha256Hex(recordText(A)),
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

export function work(item: string, over: Partial<GraphWorkItem> = {}): GraphWorkItem {
  return {
    kind: "graph_items",
    entry_id: `entry-${item.replace(/\W/g, "-")}`,
    item,
    reason: "new",
    revision: sha256Hex(recordText(item)),
    roles: ["waiting_on"],
    mode: "shadow",
    title: `About ${item}`,
    opened: "2026-11-01",
    previous: null,
    answer: null,
    ...over,
  };
}

export function judgeRun(over: Partial<JudgeRun> = {}): JudgeRun {
  return {
    session: "judge-1",
    tools: [],
    declared: [],
    advisor: 0,
    models: ["test-model"],
    text: "",
    cost: 0.1,
    unpriced: 0,
    failure: null,
    ...over,
  };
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

export const LINK = {
  verdict: "link",
  act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] },
  evidence: [],
  reason: "ACME-3 tracks the renewal.",
};
