import { expect, test } from "bun:test";
import { createDispatchKindSources } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { graphAskLine } from "../../../skills/owner-proxy/scripts/lib/ask-marker.ts";

const at = "2026-12-29T09:58:00Z";
const scope: SourceScope = {
  config: { owner: { email: "ada@example.org", github: "ada" } } as SourceScope["config"],
  projects: ["LIVE"],
  excludeProjects: [],
};
const ask = (n: number, question: string) => ({
  id: `843b4aec-2804-42a5-9459-c6060300000${n}`,
  kind: "question",
  project: "LIVE",
  issue_key: "LIVE-3",
  artifact_id: null,
  created_at: at,
  edited_at: null,
  revision: 1,
  question,
});
const ordinary = ask(1, "Ship the export on Monday?");
const graph = ask(2, `Which way should the record go?\n\n${graphAskLine("decisions/a.md")}`);

// A server without the exclude_question_prefix filter returns every question; the
// questions source must still leave the graph kind's own asks out.
const questions = (rows: unknown[], event?: unknown) =>
  createDispatchKindSources(async (_config, path) => {
    if (path.startsWith("/api/v1/inbox?")) return rows;
    if (path.startsWith("/api/v2/events/")) return event;
    throw new Error(`Unexpected source request ${path}`);
  })[1];

test("the questions source drops a graph ask that the Inbox still returns", async () => {
  const source = questions([graph, ordinary]);
  for (const read of [source.readWaiting(scope), source.readFull(scope)]) {
    const result = await read;
    expect(result).toMatchObject({ ok: true, count: 1 });
    expect(result.ok && result.items.map((i) => i.item)).toEqual([
      `dispatch://LIVE-3/ask/${ordinary.id}`,
    ]);
  }
});

test("the questions source drops a graph ask's event and keeps an ordinary one", async () => {
  const detail = (payload: object) => ({
    id: 7,
    project: "LIVE",
    created_at: at,
    type: "ask.opened",
    payload: { ...payload, state: "open", waiting_on: "human" },
  });
  const row = { id: 7, project: "LIVE", kind: "question", type: "ask.opened" };
  expect(await questions([], detail(graph)).fromEvents?.(row, scope)).toBeNull();
  expect(await questions([], detail(ordinary)).fromEvents?.(row, scope)).toMatchObject({
    state: "waiting",
    item: { item: `dispatch://LIVE-3/ask/${ordinary.id}` },
  });
});

test("an approval that quotes the graph ask line is still an approval", async () => {
  const approvals = createDispatchKindSources(async () => [
    {
      ...graph,
      kind: "approval",
      approval: { version: 1, documents: [{ artifact_id: "a1", slug: "spec", version: 1 }] },
    },
  ])[0];
  expect(await approvals.readWaiting(scope)).toMatchObject({ ok: true, count: 1 });
});
