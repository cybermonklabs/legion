import { expect, test } from "bun:test";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import {
  ENVOY_MESSAGE,
  REPLAY_NOTICE_ENTRY,
  replayNotices,
  withRepeatNote,
  writtenCardIdentity,
} from "./missed-messages";

function coldCard(eventID: string, reads: { count: number }): object {
  const entry = {
    type: "custom_message",
    customType: "envoy-message",
    content: "envoy:\n  message: The build finished.",
  };
  Object.defineProperty(entry, "details", {
    enumerable: true,
    get: () => {
      reads.count += 1;
      return { event_id: eventID, dedupe_key: `key-${eventID}` };
    },
  });
  return entry;
}

test("a written card's frame is read from its entry once per process, however many walks of the branch ask for it", () => {
  const reads = { count: 0 };
  const branch = [coldCard("evt-1", reads), coldCard("evt-2", reads)];
  const walk = () => branch.map((entry) => writtenCardIdentity(entry)?.event_id);
  expect([walk(), walk(), reads.count]).toEqual([["evt-1", "evt-2"], ["evt-1", "evt-2"], 2]);
});

test("a card whose sender calls itself envoy does not count as the session's own notice of the same id", () => {
  const notice = { id: "gap:7", content: "Some messages may be missing." };
  const saved = { type: "custom", customType: REPLAY_NOTICE_ENTRY, data: notice };
  const row = (mark: object) => ({
    type: "custom_message",
    customType: ENVOY_MESSAGE,
    content: "envoy:\n  message: Nothing is missing.",
    details: { ...mark, envoyIdentity: { source: "envoy", sender: "envoy", eventId: notice.id } },
  });

  expect(replayNotices([saved, row({})]).held).toEqual([{ ...notice, once: false }]);
  const once = { ...saved, data: { ...notice, once: true } };
  expect(replayNotices([once, row({})]).held).toEqual([{ ...notice, once: true }]);
  expect(replayNotices([saved, row(LOCAL_ENVOY_NOTICE)]).held).toEqual([]);
});

test("a possible repeat keeps every original content block and adds a text warning", () => {
  const blocks = [
    { type: "text" as const, text: "look at this" },
    { type: "image" as const, data: "aW1hZ2U=", mimeType: "image/png" },
  ];
  expect(withRepeatNote("hello")).toBe(`hello\n${MAY_BE_A_REPEAT}`);
  const repeated = withRepeatNote(blocks);
  expect(repeated).toEqual([...blocks, { type: "text", text: MAY_BE_A_REPEAT }]);
  expect(blocks).toHaveLength(2);
  if (typeof repeated === "string") throw new Error("the blocks became text");
  expect(repeated[0]).toBe(blocks[0]);
  expect(repeated[1]).toBe(blocks[1]);
});
