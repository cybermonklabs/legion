import { expect, test } from "bun:test";
import { HANDOFF_PROMPT, userTextMessage } from "@legion/pi-shared/context-request";
import { type RereadMemory, rereadMessages, withFreshReread } from "./context-reread";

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

function memory(): RereadMemory {
  return { text: newerText, due: false, readAt: undefined };
}

test("rebuilds both recorded reads in place", async () => {
  expect(await rereadMessages(request, memory(), { entry, marker })).toEqual([
    first,
    userTextMessage(olderText),
    second,
    userTextMessage(newerText),
    third,
  ]);
});

test("fresh-only placement never restores a recorded copy", async () => {
  expect(await withFreshReread(request, async () => undefined)).toBeUndefined();
  const text = `${marker} fresh`;
  expect(await withFreshReread(request, async () => text)).toEqual([
    first,
    second,
    third,
    userTextMessage(text),
  ]);
});

test("a handoff helper does not read a due context or replay a recorded copy", async () => {
  const handoff = {
    role: "user",
    attribution: "agent",
    timestamp: 4,
    content: [{ type: "text", text: HANDOFF_PROMPT }],
  };
  const directed = {
    ...request,
    messages: [...request.messages, handoff, userTextMessage("Another hook's request-only note")],
  };
  expect(
    await withFreshReread(directed, async () => {
      throw new Error("the handoff helper must not read");
    })
  ).toBeUndefined();
});
