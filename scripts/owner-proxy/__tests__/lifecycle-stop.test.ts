import { expect, test } from "bun:test";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  lifecycleState,
  stopLifecycle,
} from "../../../skills/owner-proxy/scripts/lib/lifecycle-state.ts";

const at = "2026-01-01T00:00:00.000Z";
const item = "dispatch://EXAMPLE-1/ask/waiting";
const judge = "judge-session";
const identity = { session: judge, actor: judge, at };
const scope = { kind: "questions", item, revision: null, mode: "decide" } as const;

function scenario(phase: string) {
  const records: ProxyEntry[] = [
    { ...identity, type: "start", kind: "proxy", id: "start" },
    { ...identity, ...scope, type: "judging", id: "judge", judge_session: judge },
  ];
  if (phase !== "judging") {
    records.push({ ...identity, ...scope, type: phase, id: phase });
  }
  const store = {
    async read() {
      return [...records];
    },
    async append(fields: { type: string; kind: string }, ifLatest?: string) {
      if (
        ifLatest !== undefined &&
        records.findLast((entry) => entry.item === item)?.id !== ifLatest
      )
        return null;
      const entry = { ...identity, ...fields, id: `entry-${records.length}` };
      records.push(entry);
      return entry;
    },
  };
  return { records, store };
}

test.each([
  ["judging", "stop"],
  ["sending", "read_back"],
  ["sent", "read_back"],
])("stop records the boundary and returns %s work for %s", async (phase, action) => {
  const { records, store } = scenario(phase);
  const pending = await stopLifecycle(store, "Owner requested stop");
  expect(records.at(-1)).toMatchObject({ type: "stop", kind: "proxy" });
  expect(pending).toEqual([expect.objectContaining({ item, phase, action, judge_session: judge })]);
  expect(lifecycleState(await store.read()).active).toBe(false);
});

test("stop cancels an intent whose send phase never began", async () => {
  const { records, store } = scenario("intent");
  const pending = await stopLifecycle(store, "Owner requested stop");
  expect(records.slice(-2)).toEqual([
    expect.objectContaining({ type: "stop", kind: "proxy" }),
    expect.objectContaining({ type: "cancelled", kind: "questions", item, intent_id: "intent" }),
  ]);
  expect(pending).toEqual([]);
});

test("a stopped intent is cancelled with its original request binding", async () => {
  const { records, store } = scenario("intent");
  const intent = records.at(-1);
  if (!intent) throw new Error("Expected a saved intent");
  const binding = { arrived: at, revision_arrived: "2026-01-01T00:01:00.000Z" };
  Object.assign(intent, binding);
  expect(await stopLifecycle(store, "Owner requested stop")).toEqual([]);
  expect(records.at(-1)).toMatchObject({ ...binding, type: "cancelled", intent_id: intent.id });
});

test("stop does not reopen a confirmed write", async () => {
  const { records, store } = scenario("confirmed");
  const pending = await stopLifecycle(store, "Owner requested stop");
  expect(records.at(-1)).toMatchObject({ kind: "proxy", type: "stop" });
  expect(pending).toEqual([]);
});

test("a sending receipt committed during stop prevents intent cancellation", async () => {
  const { records, store } = scenario("intent");
  const append = store.append;
  store.append = async (fields, ifLatest) => {
    if (fields.type === "cancelled") {
      records.push({ ...identity, ...scope, type: "sending", id: "concurrent-send" });
    }
    return append(fields, ifLatest);
  };
  const pending = await stopLifecycle(store, "Owner requested stop");
  expect(records.some((entry) => entry.type === "cancelled")).toBe(false);
  expect(pending).toEqual([
    expect.objectContaining({
      item,
      phase: "sending",
      action: "read_back",
      entry_id: "concurrent-send",
    }),
  ]);
});

test("keeps a follow-through send pending until its result is recorded", async () => {
  const { records, store } = scenario("confirmed");
  records.push({
    ...identity,
    ...scope,
    type: "follow_claim",
    state: "sending",
    id: "follow-write",
    session: "follow-worker",
  });
  records.push({ ...identity, ...scope, type: "verdict", id: "late-verdict" });
  expect(await stopLifecycle(store, "Owner requested stop")).toEqual([
    expect.objectContaining({
      item,
      phase: "follow_claim",
      action: "read_back",
      worker_session: "follow-worker",
      entry_id: "follow-write",
    }),
  ]);
  records.push({
    ...identity,
    ...scope,
    type: "followed",
    state: "final",
    id: "unrelated-receipt",
    claim_id: "a-different-claim",
  });
  expect(await stopLifecycle(store, "Owner requested stop")).toMatchObject([
    { entry_id: "follow-write", action: "read_back" },
  ]);
  records.push({
    ...identity,
    ...scope,
    type: "followed",
    state: "final",
    id: "follow-receipt",
    claim_id: "follow-write",
  });
  expect(await stopLifecycle(store, "Owner requested stop")).toEqual([]);
});

test("stop lists the current checkpoint when a worker takes over the same write", async () => {
  const { records, store } = scenario("confirmed");
  const sending = {
    ...identity,
    ...scope,
    type: "follow_claim",
    state: "sending",
    action_key: `owner-proxy:${"a".repeat(64)}`,
  };
  records.push(
    { ...sending, id: "first-write" },
    { ...sending, id: "replayed-write", session: "replacement-worker" },
    { ...sending, id: "other-write", action_key: `owner-proxy:${"b".repeat(64)}` }
  );
  const pending = await stopLifecycle(store, "Owner requested stop");
  expect(pending.map(({ entry_id }) => entry_id).sort()).toEqual(["other-write", "replayed-write"]);

  records.push({
    ...identity,
    ...scope,
    type: "followed",
    state: "final",
    id: "replayed-receipt",
    claim_id: "replayed-write",
  });
  expect(await stopLifecycle(store, "Owner requested stop")).toMatchObject([
    { entry_id: "other-write", action: "read_back" },
  ]);
});
