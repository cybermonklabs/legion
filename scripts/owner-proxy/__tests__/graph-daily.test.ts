import { expect, test } from "bun:test";
import {
  type GraphDailyDeps,
  graphDailyLines,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/daily.ts";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import type { WakeRecord } from "../../../skills/owner-proxy/scripts/kinds/graph-items/wakes.ts";
import { config, entry, graphCtx, HOUR_MS, NOW } from "./fixtures/graph-kind.ts";

const DAY = "2026-12-10";
const EMPTY = { runs: [], bad: [] };

function deps(calls: string[]): GraphDailyDeps {
  return {
    metrics: async () => {
      calls.push("metrics");
      return { points: [] };
    },
    ctx: graphCtx({}, calls),
    get: async (path) => {
      calls.push(`GET ${path}`);
      return { status: 404, body: {} };
    },
    gh: async (route) => {
      calls.push(`gh ${route}`);
      return { status: 404, body: {} };
    },
    outcomesOf: async (path) => {
      calls.push(`outcomes ${path}`);
      return { events: [], undated: [] };
    },
    now: () => NOW,
  };
}

function unreadable(reason: string): WakeRecord {
  return {
    at: new Date(NOW.getTime() - HOUR_MS).toISOString(),
    source: "graph_items",
    ok: false,
    reason,
    dispatch_actor: null,
  };
}

test("graph_items not in the config gives its status line and reads nothing", async () => {
  const calls: string[] = [];
  const off = config({ mode: "off", declared: false });
  expect(
    await graphDailyLines(off, DAY, { entries: [], wakes: [], kept: EMPTY }, deps(calls))
  ).toEqual(["graph_items: off (not in config)"]);
  const unknown = entry({
    id: "e1",
    state: "unknown",
    sha_expected: "a".repeat(64),
    at: "2026-12-08T12:00:00.000Z",
  });
  const lines = await graphDailyLines(
    off,
    DAY,
    { entries: [unknown], wakes: [], kept: EMPTY },
    deps(calls)
  );
  expect(lines).toHaveLength(2);
  expect(lines[1]).toStartWith("graph_items unknown writes: 1: questions/a.md (entry e1);");
  expect(calls).toEqual([]);
});

test("a shadow day gives each line in order, and every printed line loses its escape codes", async () => {
  const calls: string[] = [];
  const wakes = [
    unreadable("ctx open --owner exited 1: \u001b[31mred\u001b[0m \u202ehidden\u202c"),
  ];
  const lines = await graphDailyLines(
    config(),
    DAY,
    { entries: [], wakes, kept: EMPTY },
    deps(calls)
  );
  expect(lines).toEqual([
    "graph_items: shadow",
    `graph_items shadow verdicts by act, ${DAY}: close 0, link 0, hand_on 0, ask 0`,
    `graph_items shadow writes by act, ${DAY}: close 0, link 0, hand_on 0, ask 0`,
    `graph_items shadow reversals, ${DAY}: 0`,
    `graph_items shadow asks, ${DAY}: made 0, reused 0`,
    `graph_items unreadable wakes, ${DAY}: 1 of 1; latest: ctx open --owner exited 1: [31mred[0m hidden`,
    `graph_items shadow model cost, ${DAY}: $0.00 over 0 judge runs`,
    "graph_items cost per acted-on item: off (graph.metrics_project not set)",
    "graph_items shadow, outcome within 7 days: 0 of 0 agree (close 0/0, link 0/0, hand_on 0/0, ask 0/0); 0 with no outcome",
  ]);
  expect(calls).toEqual([]);
});

test("a kind turned off still reports the day's verdicts and model cost, and reads nothing", async () => {
  const calls: string[] = [];
  const link: GraphEntry["act"] = {
    type: "link",
    urls: ["https://dispatch.example/issues/ACME-3"],
  };
  const act = entry({ id: "e1", state: "final", mode: "decide", verdict: "link", act: link });
  const run = {
    at: NOW.toISOString(),
    mode: "decide" as const,
    cost: 0.5,
    unpriced: 0,
    advisor: 0,
  };
  const input = { entries: [act], wakes: [], kept: { runs: [run], bad: [] } };
  expect(await graphDailyLines(config({ mode: "off" }), DAY, input, deps(calls))).toEqual([
    "graph_items: off",
    `graph_items decide verdicts by act, ${DAY}: close 0, link 1, hand_on 0, ask 0`,
    `graph_items decide writes by act, ${DAY}: close 0, link 0, hand_on 0, ask 0`,
    `graph_items decide reversals, ${DAY}: 0`,
    `graph_items decide asks, ${DAY}: made 0, reused 0`,
    `graph_items decide model cost, ${DAY}: $0.50 over 1 judge runs`,
  ]);
  expect(calls).toEqual([]);
});

test("a decide day has no agreement line", async () => {
  const lines = await graphDailyLines(
    config({ mode: "decide" }),
    DAY,
    { entries: [], wakes: [], kept: EMPTY },
    deps([])
  );
  expect(lines[0]).toBe("graph_items: decide");
  expect(lines.filter((l) => l.startsWith("graph_items shadow"))).toEqual([]);
  expect(lines).toHaveLength(8);
});
