import { expect, test } from "bun:test";
import { findQueuedTake } from "./no-native-ask-codex-delivery";
import type { WireRow } from "./no-native-ask-codex-runtime";

const thread = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b";
const clientId = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5c";
const submission = [{ type: "text", text: "The queued Send", text_elements: [] }];
const queuePacket = {
  id: 3,
  method: "thread/queue/add",
  params: { threadId: thread, clientUserMessageId: clientId, input: submission },
};
const queued: WireRow = {
  route: "backend",
  direction: "client",
  sequence: 20,
  connection: 2,
  packet: queuePacket,
  forwarded: queuePacket,
};
const takePacket = {
  method: "item/completed",
  params: {
    threadId: thread,
    item: {
      type: "userMessage",
      id: "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5d",
      clientId,
      content: [{ type: "text", text: "The queued Send", text_elements: [] }],
    },
  },
};
const take: WireRow = {
  route: "backend",
  direction: "server",
  sequence: 30,
  connection: 2,
  packet: takePacket,
  forwarded: takePacket,
};
const ordinaryPacket = { ...queuePacket, id: 2, method: "turn/start" };
const ordinary: WireRow = {
  ...queued,
  connection: 1,
  packet: ordinaryPacket,
  forwarded: ordinaryPacket,
};

test("a completed user message with the submitted content and unique ID proves the queue take", () => {
  expect(findQueuedTake([{ ...ordinary, sequence: 9 }, queued, take], queued, thread, 10)).toBe(
    take
  );
});

test("the same ID with different native content cannot prove the queue take", () => {
  const packet = {
    ...takePacket,
    params: {
      ...takePacket.params,
      item: {
        ...takePacket.params.item,
        content: [{ type: "text", text: "An ordinary turn", text_elements: [] }],
      },
    },
  };
  const unrelated = { ...take, packet, forwarded: packet };
  expect(findQueuedTake([queued, unrelated], queued, thread, 10)).toBeUndefined();
});

test("another input request using the same ID makes an otherwise matching take ambiguous", () => {
  expect(
    findQueuedTake([{ ...ordinary, sequence: 15 }, queued, take], queued, thread, 10)
  ).toBeUndefined();
  expect(
    findQueuedTake([queued, take, { ...ordinary, sequence: 35 }], queued, thread, 10)
  ).toBeUndefined();
});
