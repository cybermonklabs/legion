import { expect, test } from "bun:test";
import type { WakeContext } from "@legion/pi-shared/wake-context";
import { createWakeContextJournal } from "./wake-context";

const context: WakeContext = {
  id: "41",
  content: "The original message is unavailable. Review round review-entry-41.",
  wakeKind: "role_message",
  eventId: "event-41",
};

function journal() {
  const entries: unknown[] = [];
  let fail = false;
  let writes = 0;
  const manager = {
    getEntries: () => entries,
    ensureOnDisk: async () => undefined,
    flush: async () => {
      writes += 1;
      if (fail) throw new Error("journal unavailable");
    },
  };
  const make = () => createWakeContextJournal({
    manager: () => manager,
    appendEntry: (customType, data) => entries.push({ type: "custom", customType, data }),
  });
  return { entries, make, writes: () => writes, fail: (value: boolean) => { fail = value; } };
}

const task = { role: "user", content: [{ type: "text", text: "independent event" }], timestamp: 1 };
const reply = { role: "assistant", content: [{ type: "text", text: "event reply" }], timestamp: 2 };

test("a failed journal save stays unusable until replay persists one copy", async () => {
  const host = journal();
  const saved = host.make();
  host.fail(true);
  await expect(saved.save(context)).rejects.toThrow("journal unavailable");
  expect(saved.messages([task])).toBeUndefined();
  host.fail(false);
  await saved.save(context);
  await saved.save(context);
  expect(host.entries).toHaveLength(1);
  expect(host.writes()).toBe(2);
  const messages = saved.messages([task]);
  expect(messages).toHaveLength(2);
  expect(messages?.[1]).toMatchObject({
    role: "custom", customType: "legion-wake-context", content: context.content,
    details: { id: "41", wakeKind: "role_message", eventId: "event-41" },
  });
});

test("journaled context survives restart and recovery outside the active branch", async () => {
  const host = journal();
  await host.make().save(context);
  const resumed = host.make();
  resumed.restore(host.entries);
  const first = resumed.messages([task]);
  expect(first?.filter((message) => JSON.stringify(message).includes(context.content))).toHaveLength(1);
  const recovered = resumed.messages([task]);
  expect(recovered).toEqual(first);
  const duplicate = { ...first?.[1] as object };
  expect(resumed.messages([task, first?.[1], duplicate, reply])).toEqual([task, first?.[1], reply]);
});

test("busy context enters only the next request and keeps later request prefixes", async () => {
  const host = journal();
  const saved = host.make();
  const inFlight = [task];
  await saved.save(context);
  expect(inFlight).toEqual([task]);
  const first = saved.messages(inFlight);
  expect(first).toHaveLength(2);
  expect(saved.messages(structuredClone([task, reply]))).toEqual([...(first ?? []), reply]);
  await saved.save({ ...context, id: "42", content: "Followed-topic explanation." });
  const second = saved.messages([task, reply]);
  expect(second?.slice(0, 2)).toEqual(first);
  expect(second?.[2]).toBe(reply);
  expect(second?.[3]).toMatchObject({ content: "Followed-topic explanation." });
});

test("a host with no durable flush cannot acknowledge or expose a journal save", async () => {
  const entries: unknown[] = [];
  const saved = createWakeContextJournal({
    manager: () => ({ getEntries: () => entries, ensureOnDisk: async () => undefined }),
    appendEntry: (customType, data) => entries.push({ type: "custom", customType, data }),
  });
  await expect(saved.save(context)).rejects.toThrow("durable transcript flush");
  expect(entries).toEqual([]);
  expect(saved.messages([task])).toBeUndefined();
});

test("concurrent repeated saves wait for the same durable write", async () => {
  const entries: unknown[] = [];
  const pending = Promise.withResolvers<void>();
  const manager = {
    getEntries: () => entries,
    ensureOnDisk: async () => undefined,
    flush: () => pending.promise,
  };
  const saved = createWakeContextJournal({
    manager: () => manager,
    appendEntry: (customType, data) => entries.push({ type: "custom", customType, data }),
  });
  const first = saved.save(context);
  const duplicate = saved.save(context);
  expect(entries).toHaveLength(1);
  expect(saved.messages([task])).toBeUndefined();
  pending.resolve();
  await Promise.all([first, duplicate]);
  expect(saved.messages([task])).toHaveLength(2);
});
