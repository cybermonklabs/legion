import { expect, test } from "bun:test";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { stopLifecycle } from "../../../skills/owner-proxy/scripts/lib/lifecycle-state.ts";

test("a source observation does not hide an interrupted GitHub reversal from stop", async () => {
  const judge = "judge-session";
  const identity = { session: judge, actor: judge, at: "2026-01-01T00:00:00.000Z" };
  const reversing = {
    ...identity,
    kind: "code_owner_reviews",
    item: "https://github.com/example/service/pull/19",
    revision: "judged HEAD",
    type: "stale_caught",
    id: "reversal-in-flight",
    state: "undo_pending",
    undo_state: "sending",
    judge_session: judge,
    intent_id: "original-review",
  };
  const records: ProxyEntry[] = [
    { ...identity, type: "start", kind: "proxy", id: "start" },
    reversing,
    {
      ...identity,
      item: reversing.item,
      revision: reversing.revision,
      kind: reversing.kind,
      type: "owner_answer",
      id: "concurrent-source-observation",
    },
  ];
  const store = {
    async read() {
      return [...records];
    },
    async append(fields: { type: string; kind: string }) {
      const entry = { ...identity, ...fields, id: `entry-${records.length}` };
      records.push(entry);
      return entry;
    },
  };
  expect(await stopLifecycle(store, "Owner requested stop")).toMatchObject([
    { entry_id: reversing.id, judge_session: judge, action: "read_back" },
  ]);
  records.push({ ...reversing, id: "reversal-confirmed", state: "retry", undo_state: "reversed" });
  expect(await stopLifecycle(store, "Owner requested stop")).toEqual([]);
});
