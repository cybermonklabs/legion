import assert from "node:assert/strict";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { readGoalContext } from "./goal-context";
import { readGoalContext as readOld } from "./goal-context-old";

const { SERVER = "", TOKEN = "", GOAL_ROOT: root = "", PLAN = "" } = process.env;
const now = Date.now();
const state = {
  issues: {
    [root]: {
      tree: root,
      phase: "implementing",
      status: "in_progress",
      priority: null,
      resolvedPriority: null,
      goal: { openedAt: "2026-12-01T00:00:00Z", nextCheckAt: "2026-12-01T01:00:00Z" },
      plan: { document: PLAN, version: 1, source: "document" },
      tasks: [{ id: "one", state: "running" }],
    },
  },
} as never;
async function read(reader: typeof readGoalContext) {
  const routes: string[] = [];
  const recorded = Object.assign(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const answer = await fetch(input, init);
      const url = new URL(input instanceof Request ? input.url : input);
      routes.push(`${answer.status} ${url.pathname}${url.search}`);
      return answer;
    },
    { preconnect: fetch.preconnect }
  );
  const dispatch = new DispatchClient(SERVER, bearerCredential(TOKEN), recorded);
  return { result: await reader({ root, state, dispatch, now: () => now }), routes: routes.sort() };
}
const before = await read(readOld as never);
const after = await read(readGoalContext);
for (const [name, { routes }] of Object.entries({ before, after }))
  console.log(`${name}: ${routes.length} requests\n  ${routes.join("\n  ")}`);
console.log(after.result.kind === "read" ? after.result.text : JSON.stringify(after.result));
if (after.result.kind !== "read") console.log(`before: ${JSON.stringify(before.result)}`);
assert.ok(after.routes.every((route) => !route.includes("/api/v1/")), "the new code asks /api/v1");
assert.ok(before.routes.some((route) => route.includes("/api/v1/")), "the old code asks no /api/v1");
assert.deepEqual(after.result, before.result);
