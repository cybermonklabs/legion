import { expect, test } from "bun:test";
import {
  GraphConfigError,
  graphConfigOf,
  parseDuration,
} from "../../../skills/owner-proxy/scripts/lib/graph-config.ts";

const GRAPH = {
  person: "Ada Lovelace",
  server: "http://ctx.example-tailnet.ts.net",
  repository: "acme/graph",
};

function base(extra: Record<string, unknown>): Record<string, unknown> {
  return {
    owner: { email: "ada@example.org", github: "ada" },
    records: "dispatch://ACME",
    ...extra,
  };
}

test("an absent kinds.graph_items reads as off and says so", () => {
  const c = graphConfigOf(base({ kinds: { approvals: "shadow" } }), parseDuration);
  expect(c).toMatchObject({ mode: "off", declared: false, person: "" });
});

test("shadow takes graph.person, graph.server, graph.repository and due.graph_item", () => {
  const c = graphConfigOf(
    base({ kinds: { graph_items: "shadow" }, graph: GRAPH, due: { graph_item: "24h" } }),
    parseDuration
  );
  expect(c).toMatchObject({
    mode: "shadow",
    declared: true,
    ...GRAPH,
    recordsProject: "ACME",
    ownerEmail: "ada@example.org",
    ownerGithub: "ada",
    verdictDueMs: 86_400_000,
    metricsProject: "",
  });
});

test("graph.metrics_project names the project the cost line reads, and absent reads as empty", () => {
  const config = (graph: Record<string, unknown>) =>
    graphConfigOf(
      base({ kinds: { graph_items: "shadow" }, graph, due: { graph_item: "24h" } }),
      parseDuration
    );
  expect(config({ ...GRAPH, metrics_project: "acme-metrics" }).metricsProject).toBe("acme-metrics");
  expect(config(GRAPH).metricsProject).toBe("");
});

test.each([
  [{ kinds: { graph_items: "on" } }, "kinds.graph_items must be off, shadow or decide"],
  [
    {
      kinds: { graph_items: "shadow" },
      due: { graph_item: "24h" },
      graph: { ...GRAPH, person: undefined },
    },
    "graph.person is required when kinds.graph_items is shadow",
  ],
  [
    {
      kinds: { graph_items: "decide" },
      due: { graph_item: "24h" },
      graph: { ...GRAPH, server: "ctx.example" },
    },
    "graph.server must be an http or https URL",
  ],
  [
    {
      kinds: { graph_items: "shadow" },
      due: { graph_item: "24h" },
      graph: { ...GRAPH, repository: "graph" },
    },
    "graph.repository must be <owner>/<repo>",
  ],
  [
    {
      kinds: { graph_items: "shadow" },
      due: { graph_item: "24h" },
      graph: { ...GRAPH, metrics_project: "Acme_Metrics" },
    },
    "graph.metrics_project must be a Google Cloud project id",
  ],
  [
    {
      kinds: { graph_items: "shadow" },
      due: { graph_item: "24h" },
      graph: { ...GRAPH, metrics_project: 42 },
    },
    "graph.metrics_project must be a Google Cloud project id",
  ],
  [
    { kinds: { graph_items: "shadow" }, graph: GRAPH },
    "due.graph_item is required when kinds.graph_items is shadow",
  ],
  [
    {
      kinds: { graph_items: "shadow" },
      graph: GRAPH,
      due: { graph_item: "24h" },
      projects: { ACME: { kinds: { graph_items: "decide" } } },
    },
    "projects.ACME.kinds.graph_items: graph_items takes its mode from kinds.graph_items only",
  ],
  [{ records: "ACME", kinds: { graph_items: "off" } }, "records must be dispatch://<KEY>"],
  [
    {
      owner: { github: "ada" },
      kinds: { graph_items: "shadow" },
      graph: GRAPH,
      due: { graph_item: "24h" },
    },
    "owner.email is required when kinds.graph_items is shadow",
  ],
  [
    {
      owner: { email: "ada@example.org" },
      kinds: { graph_items: "decide" },
      graph: GRAPH,
      due: { graph_item: "24h" },
    },
    "owner.github is required when kinds.graph_items is decide",
  ],
])("refuses %j", (extra, message) => {
  expect(() => graphConfigOf(base(extra), parseDuration)).toThrow(new GraphConfigError(message));
});

test.each([
  ["24h", 86_400_000],
  ["30m", 1_800_000],
  ["90s", 90_000],
  ["2d", 172_800_000],
])("parseDuration reads %s", (text, ms) => {
  expect(parseDuration(text)).toBe(ms);
});

test("parseDuration refuses a value with no unit", () => {
  expect(() => parseDuration("24")).toThrow(GraphConfigError);
});
