import { expect, test } from "bun:test";
import {
  HANDLED_ATTEMPT_ENTRY,
  requestedWriteReceipts,
  WRITE_RESERVATION_ENTRY,
  writtenUserTurnAttempts,
} from "./dispatch-user-turn";

const handled = (message_id: string, attempt = 1) => ({
  type: "custom",
  customType: HANDLED_ATTEMPT_ENTRY,
  data: { message_id, attempt },
});
const intent = (message_id: string, requested: boolean) => ({
  type: "custom",
  customType: WRITE_RESERVATION_ENTRY,
  data: { message_id, attempt: 1, requested },
});

test("a handled marker, assistant text and equal untagged user text do not prove a native write", () => {
  const entries = [
    handled("message"),
    { type: "message", message: { role: "assistant", tag: "message", content: "same words" } },
    { type: "message", message: { role: "user", content: "same words" } },
  ];
  expect(writtenUserTurnAttempts(entries)).toEqual([]);
  entries.push({
    type: "message",
    message: { role: "user", tag: "message", content: "expanded prompt" },
  });
  expect(writtenUserTurnAttempts(entries)).toEqual([{ messageId: "message", attempt: 1 }]);
});

test("legacy accepts retain their old behavior while unresolved modern reservations survive restore", () => {
  const entries = [
    handled("old"),
    handled("modern"),
    intent("legacy-server", true),
    intent("legacy-server", false),
    intent("modern", true),
  ];
  expect([...requestedWriteReceipts(entries)]).toEqual(["modern#1"]);
});
