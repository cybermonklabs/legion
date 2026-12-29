import { expect, test } from "bun:test";
import {
  type ActedOnDeps,
  actedOnCostLine,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/daily-cost.ts";
import type { MetricsGet } from "../../../skills/owner-proxy/scripts/kinds/graph-items/metrics.ts";
import type { WakeRecord } from "../../../skills/owner-proxy/scripts/kinds/graph-items/wakes.ts";
import { Unreadable } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { A, B, config, graphCtx } from "./fixtures/graph-kind.ts";
import { C, recordHistory } from "./fixtures/record-history.ts";

const COST = config({ metricsProject: "acme-metrics" });

function wake(at: string, paths: string[]): WakeRecord[] {
  return [
    {
      at,
      source: "graph_items",
      ok: true,
      owner: [],
      waiting_on: paths,
      items: paths.length,
      listed: [],
      running: 0,
      waiting: 0,
      dispatch_actor: null,
    },
  ];
}

function points(list: { end: string; mean: number; count: number }[], asked: string[]): MetricsGet {
  return async (project, _filter, start, end) => {
    asked.push(`${project} ${start} ${end}`);
    return { points: list.map((p) => ({ ...p, start: p.end })) };
  };
}

function deps(metrics: MetricsGet, calls: string[]): ActedOnDeps {
  return {
    metrics,
    ctx: graphCtx({}, calls),
    get: async (path) => {
      calls.push(`GET ${path}`);
      return { status: 404, body: {} };
    },
    gh: recordHistory(calls),
    now: () => new Date("2026-12-10T12:00:00.000Z"),
  };
}

test("the acted-on cost is off when graph.metrics_project is not set, and reads nothing", async () => {
  const calls: string[] = [];
  expect(await actedOnCostLine(config(), "2026-12-09", [], deps(points([], calls), calls))).toBe(
    "graph_items cost per acted-on item: off (graph.metrics_project not set)"
  );
  expect(calls).toEqual([]);
});

test("the acted-on cost is UNKNOWN when the cost series cannot be read, and no history is read", async () => {
  const calls: string[] = [];
  const asked: string[] = [];
  const metrics: MetricsGet = async (project, _f, start, end) => {
    asked.push(`${project} ${start} ${end}`);
    throw new Unreadable("Cloud Monitoring answered 404 NOT_FOUND");
  };
  expect(
    await actedOnCostLine(
      COST,
      "2026-12-09",
      wake("2026-12-08T23:00:00.000Z", [A]),
      deps(metrics, calls)
    )
  ).toBe(
    "graph_items cost per acted-on item: UNKNOWN (the ctx-agent-cost-usd series of acme-metrics cannot be read: Cloud Monitoring answered 404 NOT_FOUND)"
  );
  expect(asked).toEqual(["acme-metrics 2026-12-09T00:00:00.000Z 2026-12-10T00:00:00.000Z"]);
  expect(calls).toEqual([]);
});

test("the acted-on cost is UNKNOWN when no wake read the graph before the day began", async () => {
  const metrics = points([{ end: "2026-12-09T06:00:00Z", mean: 2, count: 3 }], []);
  expect(
    await actedOnCostLine(
      COST,
      "2026-12-09",
      wake("2026-12-09T12:00:00.000Z", [A]),
      deps(metrics, [])
    )
  ).toBe(
    "graph_items cost per acted-on item: UNKNOWN (the items acted on 2026-12-09 cannot be read: no readable wake at or before 2026-12-09T00:00:00Z, so the records open that day are not known)"
  );
});

test("the acted-on cost divides the day's cost by the open records whose history shows an outcome that day", async () => {
  const calls: string[] = [];
  const day = points(
    [
      { end: "2026-12-09T06:00:00Z", mean: 2, count: 2 },
      { end: "2026-12-09T18:00:00Z", mean: 1, count: 2 },
    ],
    []
  );
  expect(
    await actedOnCostLine(
      COST,
      "2026-12-09",
      wake("2026-12-08T23:00:00.000Z", [A, B, C]),
      deps(day, calls)
    )
  ).toBe("graph_items cost per acted-on item: $3.00 (6.00 over 2 items, 2026-12-09)");
  expect(calls.filter((c) => c.includes("ref=c"))).toEqual([]);
  const before = points([{ end: "2026-12-08T06:00:00Z", mean: 5, count: 1 }], []);
  expect(
    await actedOnCostLine(
      COST,
      "2026-12-08",
      wake("2026-12-07T23:00:00.000Z", [A, B, C]),
      deps(before, [])
    )
  ).toBe("graph_items cost per acted-on item: $5.00 (5.00 over 1 items, 2026-12-08)");
});
