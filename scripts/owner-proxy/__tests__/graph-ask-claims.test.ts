import { expect, test } from "bun:test";
import { createDispatchKindSources } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { appendGraphRecord } from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import {
  registeredKind,
  type SourceScope,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { graphAskLine } from "../../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { graphClaims } from "../../../skills/owner-proxy/scripts/lib/wake-graph-claims.ts";
import { entry, LINK } from "./fixtures/graph-kind.ts";
import { A, B, current, poll, usePolls } from "./fixtures/graph-poll-harness.ts";

usePolls();

const MADE = "843b4aec-2804-42a5-9459-c60603000001";
const REPLACED = "843b4aec-2804-42a5-9459-c60603000002";
const STRANGER = "843b4aec-2804-42a5-9459-c60603000003";

const asked = (id: string | null, item: string) => ({
  type: "ask",
  ask_id: id,
  project: "REC",
  reused: false,
  tracked_by: id === null ? null : `dispatch://REC/artifact/a/ask/${id}`,
  question: `Renew the contract?\n\n${graphAskLine(item)}`,
  options: [{ label: "Renew", description: "One more year." }],
  drafts: [],
});

async function recorded(n: number, over: Partial<GraphEntry>) {
  const id = `01930000-0000-7000-8000-00000000010${n}`;
  const at = new Date(Date.now() - (10 - n) * 60_000).toISOString();
  await appendGraphRecord(current.deps, "REC", entry({ id, at, state: "final", ...over }));
}

// The engine's own reader of the claims, as wake.ts builds it for the questions source.
const claims = () => {
  const config = loadConfig(current.configPath);
  return graphClaims(config, registeredKind("graph_items")?.source)();
};

test("graph_items claims every ask id its records hold, even one a later verdict replaced, and the questions source leaves those asks out", async () => {
  poll("decide", {});
  await recorded(1, { verdict: "ask", act: asked(REPLACED, A) as never });
  await recorded(2, { verdict: "link", act: LINK.act as never });
  await recorded(3, { verdict: "ask", act: asked(MADE, B) as never, item: B });
  await recorded(4, { verdict: "ask", act: asked(null, A) as never, state: "in_progress" });
  expect([...(await claims())].sort()).toEqual([MADE, REPLACED]);

  const row = (id: string, question: string) => ({
    id,
    kind: "question",
    project: "LIVE",
    issue_key: "LIVE-3",
    artifact_id: null,
    created_at: "2026-12-29T09:58:00Z",
    edited_at: null,
    revision: 1,
    question,
  });
  // A stranger's ask that copies the marker line is still the owner's question.
  const rows = [
    row(MADE, asked(MADE, B).question),
    row(REPLACED, asked(REPLACED, A).question),
    row(STRANGER, `Copy this?\n\n${graphAskLine(A)}`),
  ];
  const questions = createDispatchKindSources(async () => rows)[1];
  const scope: SourceScope = {
    config: loadConfig(current.configPath),
    projects: ["LIVE"],
    claimedGraphAsks: claims,
  };
  const read = await questions.readWaiting(scope);
  expect(read.ok && read.items.map((i) => i.item)).toEqual([`dispatch://LIVE-3/ask/${STRANGER}`]);
});

test("graph_items in shadow claims no ask, since a shadow ask is never made", async () => {
  poll("shadow", {});
  await recorded(1, { verdict: "ask", act: asked(null, A) as never });
  expect([...(await claims())]).toEqual([]);
});

test("records that cannot be read make the claim fail, so the engine leaves out no ask", async () => {
  poll("decide", {});
  await recorded(1, { verdict: "ask", act: asked(MADE, A) as never });
  const get = current.deps.dispatchGet;
  current.deps.dispatchGet = async (path) =>
    path.includes("artifacts?unlinked") ? { status: 500, body: { error: "down" } } : get(path);
  const config = loadConfig(current.configPath);
  const source = registeredKind("graph_items")?.source;
  await expect(
    source?.claimDispatchQuestions?.({ config }) ?? Promise.resolve(null)
  ).rejects.toThrow();
  expect([...(await claims())]).toEqual([]);
});
