import { expect, test } from "bun:test";
import { changeOfNames } from "./session-mail-news";
import { type FollowPayload, hostRecord, type HostRecord } from "./records";
import { createFollowWriter } from "./removals";
import { savedFollows } from "./saved-follows";

const T = "notifications.team.platform";
const BINDING = { sessionId: "ses_play", journalId: "ses_play" };
const timeOf = (view: { records: any[] }) => (savedFollows(view as any) as any).lastAskAt?.get(T);

function journal(first: readonly (readonly [FollowPayload, number])[]) {
  const records: { raw: string; record: HostRecord }[] = first.map(([payload, at]) => ({
    raw: "",
    record: hostRecord(BINDING, "follow-change", payload, at),
  }));
  let clock = 0;
  const writer = (drops: boolean, known: "view" | "kept") => {
    const restored = savedFollows({ records } as any).state;
    return createFollowWriter({
      binding: BINDING,
      now: () => clock,
      inOrder: (write) => write(),
      saved: async (held) => (known === "view" ? savedFollows({ records } as any).state : (held ?? restored)),
      current: async () => savedFollows({ records } as any),
      append: async (change, askedAt) => {
        records.push({ raw: "", record: hostRecord(BINDING, "follow-change", change, drops ? clock : (askedAt ?? clock)) });
      },
      appendIf: async () => true,
    } as any);
  };
  return { records, writer, at: (ms: number) => void (clock = ms) };
}
const wish = { native: { changes: [{ id: "w1", topic: T, kind: "follow" }] } } as any;

test("a: first list saved on the relay, name asked at 1000 on the native path, list saved at 9000", async () => {
  const j = journal([]);
  j.records.push({ raw: "", record: hostRecord(BINDING, "native-session", { changes: wish.native.changes } as any, 1000) });
  j.records.push({ raw: "", record: hostRecord(BINDING, "follow-change", { operation: "change", added: { asked: [T] }, removed: {} }, 1000) });
  console.log("a before", timeOf(j as any), "state", savedFollows(j as any).state);
  for (const known of ["view", "kept"] as const) {
    const k = { ...j, records: j.records };
    const w = j.writer(false, known);
    j.at(9000);
    const n = j.records.length;
    await w.save({ topics: [T], asked: [T] });
    console.log("a after", known, timeOf(j as any), JSON.stringify(j.records.slice(n).map(({ record }) => [record.payload, record.recordedAt])));
    j.records.length = n;
  }
});

test("b: takeChanges writes the topic back at 9000, asked again at 2000", async () => {
  const j = journal([
    [{ operation: "replace", topics: [T], asked: [T] }, 100],
  ]);
  const w = j.writer(false, "kept");
  j.at(150);
  await w.save({ topics: [T], asked: [T] });
  j.records.push({ raw: "", record: hostRecord(BINDING, "follow-change", { operation: "change", added: { unfollowed: [T] }, removed: { topics: [T] } }, 1000) });
  j.at(9000);
  await w.takeChanges(({ left }) => ({ topics: [...left], asked: [...left] }));
  console.log("b after", timeOf(j as any), JSON.stringify(j.records.map(({ record }) => [record.payload, record.recordedAt])));
});

test("c: a save asked at 1000 that the records take at 9000", async () => {
  for (const drops of [false, true]) {
    const j = journal([[{ operation: "replace", topics: [] }, 1]]);
    const open = Promise.withResolvers<void>();
    const clock = { at: 1000 };
    const records = j.records;
    const w = createFollowWriter({
      binding: BINDING, now: () => clock.at,
      inOrder: async (write: any) => { await open.promise; return write(); },
      saved: async () => savedFollows({ records } as any).state,
      current: async () => savedFollows({ records } as any),
      append: async (change: any, askedAt: any) => void records.push({ raw: "", record: hostRecord(BINDING, "follow-change", change, drops ? clock.at : (askedAt ?? clock.at)) }),
      appendIf: async () => true,
    } as any);
    const saving = w.save({ topics: [T], asked: [T] });
    clock.at = 9000;
    open.resolve();
    await saving;
    console.log("c", drops ? "Oh My Pi (drops askedAt)" : "Claude Code (passes askedAt)", timeOf({ records }));
  }
});
