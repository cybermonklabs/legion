import { expect, test } from "bun:test";
import { userTextMessage } from "@legion/pi-shared/context-request";
import { type RereadMemory, rereadMessages } from "./context-reread";

const entry = "test-reread";
const marker = "Test runtime:";
const olderText = `${marker} older`;
const newerText = `${marker} newer`;
const first = { role: "user", timestamp: 1 };
const second = { role: "assistant", timestamp: 2 };
const third = { role: "user", timestamp: 3 };
const branch = [
  { type: "message", id: "one", message: first },
  { type: "custom", customType: entry, data: { after: "user@1", text: olderText } },
  { type: "message", id: "two", message: second },
  { type: "custom", customType: entry, data: { after: "assistant@2", text: newerText } },
  { type: "message", id: "three", message: third },
];

const request = {
  branch,
  messages: [first, second, third],
  compacting: false,
  now: () => 1,
  lookbackMs: 0,
  read: async () => {
    throw new Error("a retained anchor needs no read");
  },
  record: () => {
    throw new Error("a retained anchor needs no new entry");
  },
};

function memory(due = false): RereadMemory {
  return { text: newerText, due, readAt: undefined };
}

test("keeps only the newer recorded read at its own anchor", async () => {
  expect(await rereadMessages(request, memory(), { entry, marker, keep: "newest" })).toEqual([
    first,
    second,
    userTextMessage(newerText),
    third,
  ]);
});

test("rebuilds both recorded reads if the caller keeps all of them", async () => {
  expect(await rereadMessages(request, memory(), { entry, marker, keep: "all" })).toEqual([
    first,
    userTextMessage(olderText),
    second,
    userTextMessage(newerText),
    third,
  ]);
});

test("a new read replaces all recorded reads in newest mode", async () => {
  const text = `${marker} after restart`;
  const entries: unknown[] = [];
  const restarted = {
    ...request,
    read: async () => ({ text, failed: false }),
    record: (_entry: string, data: unknown) => entries.push(data),
  };
  expect(await rereadMessages(restarted, memory(true), { entry, marker, keep: "newest" })).toEqual([
    first,
    second,
    third,
    userTextMessage(text),
  ]);
  expect(entries).toEqual([{ after: "user@3", text }]);
});
