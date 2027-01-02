import { expect, test } from "bun:test";
import { strict as assert } from "node:assert";
import { readDispatchInbox } from "../../../skills/owner-proxy/scripts/kinds/dispatch/inbox-source.ts";
import { createDispatchKindSources } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { observationKey } from "../../../skills/owner-proxy/scripts/lib/wake-checkpoint.ts";
import { itemKey, WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";
import { listWork } from "../../../skills/owner-proxy/scripts/lib/wake-work.ts";

const at = "2026-12-29T10:00:00Z";
const replyAt = "2026-12-29T10:01:00.123456Z";
const route = "/api/v2/asks?state=open&waiting_on=me&kind=approval&limit=200";
const scope = { config: {} as SourceScope["config"] };
const approval = {
  id: "843b4aec-2804-42a5-9459-c60603000001",
  kind: "approval",
  project: "TEST",
  issue: { key: "TEST-1" },
  state: "open",
  waiting_on: "human",
  created_at: at,
  approval: {
    requested_version: 99,
    documents: [
      { artifact_id: "spec", version: 9, requested_version: 4 },
      { artifact_id: "plan", version: 8, requested_version: 2 },
    ],
  },
  last_reply: null,
};

test("a person replies and the same open approval is handed back at the same document versions", async () => {
  const paths: string[] = [];
  let row: Record<string, unknown> = approval;
  const read = async (_config: SourceScope["config"], path: string) => {
    paths.push(path);
    if (path !== route) throw new Error(`Unexpected route: ${path}`);
    return { items: [row], total: 1, limit: 200, offset: 0 };
  };
  const first = await readDispatchInbox(read, scope, "approval");
  expect(paths).toEqual([route]);
  if (!first.ok) throw new Error(first.error);
  const initial = first.items[0];
  assert(initial);
  expect(initial.revision).toEqual({
    documents: [
      { artifact_id: "plan", version: 2 },
      { artifact_id: "spec", version: 4 },
    ],
  });
  expect(initial).toHaveProperty("last_reply_at", null);

  let entryId = 0;
  const wakeScope = {
    kind: "approvals",
    mode: () => "shadow" as const,
    waiting: () => readDispatchInbox(read, scope, "approval"),
    full: () => readDispatchInbox(read, scope, "approval"),
  };
  const state = new WakeState({
    now: new Date("2026-12-29T10:02:00Z"),
    records: [],
    sources: [wakeScope],
    alwaysAsk: [],
    append: async (fields) => ({ ...fields, id: String(++entryId), at }),
    report: async () => {
      throw new Error("Unexpected report");
    },
  });
  const key = itemKey("approvals", initial.item);
  await state.discover(wakeScope, initial, "waiting_read");
  const oldEntry = state.found.get(key);
  assert(oldEntry);
  await state.append({ ...oldEntry, type: "verdict", verdict: "hold" });
  expect((await listWork(state)).work).toEqual([]);

  row = {
    ...approval,
    last_reply: { author: { kind: "user", id: "ada@example.org" }, created_at: replyAt },
  };
  const again = await readDispatchInbox(read, scope, "approval");
  if (!again.ok) throw new Error(again.error);
  const handedBack = again.items[0];
  assert(handedBack);
  expect(handedBack.item).toBe(initial.item);
  expect(handedBack.revision).toEqual(initial.revision);
  expect(handedBack).toHaveProperty("last_reply_at", replyAt);
  expect(observationKey("approvals", handedBack)).not.toBe(observationKey("approvals", initial));
  await state.discover(wakeScope, handedBack, "waiting_read");
  expect(state.latest.get(key)).toMatchObject({ type: "found", reason: "changed" });
  const newEntry = state.latest.get(key)?.id;
  assert(newEntry);
  const nextWork = (await listWork(state)).work;
  expect(nextWork).toHaveLength(1);
  expect(nextWork[0]).toMatchObject({
    entry_id: newEntry,
    reason: "changed",
    revision: initial.revision,
    last_reply_at: replyAt,
  });
  await state.discover(wakeScope, handedBack, "waiting_read");
  await state.discover(wakeScope, initial, "waiting_read");
  await state.append({ ...oldEntry, type: "verdict", verdict: "hold" });
  expect(state.latest.get(key)?.id).toBe(newEntry);
  expect((await listWork(state)).work[0]?.entry_id).toBe(newEntry);

  row = {
    ...row,
    approval: {
      ...approval.approval,
      documents: approval.approval.documents.map((document) =>
        document.artifact_id === "plan" ? { ...document, requested_version: 3 } : document
      ),
    },
  };
  const revised = await readDispatchInbox(read, scope, "approval");
  if (!revised.ok) throw new Error(revised.error);
  const revisedItem = revised.items[0];
  assert(revisedItem);
  expect(revisedItem.revision).toEqual({
    documents: [
      { artifact_id: "plan", version: 3 },
      { artifact_id: "spec", version: 4 },
    ],
  });
  expect(observationKey("approvals", revisedItem)).not.toBe(
    observationKey("approvals", handedBack)
  );
});

test("the full Inbox read walks past 200 and only a successful empty page confirms nothing waits", async () => {
  const paths: string[] = [];
  const rows = Array.from({ length: 201 }, (_, index) => ({
    ...approval,
    id: `approval-${index}`,
  }));
  const [approvals] = createDispatchKindSources(async (_, path) => {
    paths.push(path);
    if (path === route) return { items: rows.slice(0, 200), total: 201, limit: 200, offset: 0 };
    if (path === `${route}&offset=200`)
      return { items: rows.slice(200), total: 201, limit: 200, offset: 200 };
    throw new Error(`Unexpected route: ${path}`);
  });
  const result = await approvals.readFull(scope);
  expect(paths).toEqual([route, `${route}&offset=200`]);
  expect(result).toMatchObject({ ok: true, count: 201 });
  if (!result.ok) throw new Error(result.error);
  expect(result.items.at(-1)?.item).toBe("dispatch://TEST-1/ask/approval-200");
  expect(
    await readDispatchInbox(
      async () => ({ items: [], total: 0, limit: 200, offset: 0 }),
      scope,
      "approval"
    )
  ).toEqual({ ok: true, count: 0, items: [], emptyConfirmed: true });
  expect(
    await readDispatchInbox(
      async () => {
        throw new Error("response failed");
      },
      scope,
      "approval"
    )
  ).toEqual({ ok: false, error: `${route}: response failed` });
});

test("a short final page leaves a full Inbox read unreadable despite the valid first page", async () => {
  const [approvals] = createDispatchKindSources(async (_, path) => {
    if (path === route) return { items: [approval], total: 2, limit: 1, offset: 0 };
    expect(path).toBe(`${route}&offset=1`);
    return { items: [], total: 2, limit: 1, offset: 1 };
  });
  const result = await approvals.readFull(scope);
  expect(result).toMatchObject({
    count: 1,
    partialError: expect.stringContaining("invalid waiting asks page"),
  });
  expect(result.emptyConfirmed).toBeUndefined();
});
