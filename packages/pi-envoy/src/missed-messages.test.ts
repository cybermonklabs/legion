import { describe, expect, test } from "bun:test";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import {
  CONSUMER_STATE_ENTRY,
  consumerSnapshot,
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

function stateEntry(data: Record<string, unknown>): object {
  return { type: "custom", customType: CONSUMER_STATE_ENTRY, data };
}

describe("consumerSnapshot", () => {
  test("gap fields come from the newest matching entry, not independently", () => {
    const entries = [
      stateEntry({
        session_id: "ses_a",
        resume: { stream_id: "one", seq: 150 },
        gap_floor: 150,
        gap_pending: true,
        follows: { topic: 1 },
      }),
      stateEntry({
        session_id: "ses_a",
        resume: { stream_id: "one", seq: 150 },
        gap_floor: 150,
      }),
    ];
    const snap = consumerSnapshot(entries, "ses_a");
    expect(snap).toBeDefined();
    expect(snap!.gap_floor).toBe(150);
    expect(snap!.gap_pending).toBeUndefined();
  });

  test("stream switch clears gap state from earlier stream", () => {
    const entries = [
      stateEntry({
        session_id: "ses_a",
        resume: { stream_id: "one", seq: 150 },
        gap_floor: 150,
        gap_pending: true,
        follows: {},
      }),
      stateEntry({
        session_id: "ses_a",
        resume: { stream_id: "two", seq: 150 },
        follows: {},
      }),
    ];
    const snap = consumerSnapshot(entries, "ses_a");
    expect(snap).toBeDefined();
    expect(snap!.resume!.stream_id).toBe("two");
    expect(snap!.gap_floor).toBeUndefined();
    expect(snap!.gap_pending).toBeUndefined();
  });

  test("follows are delta-compressed across entries", () => {
    const entries = [
      stateEntry({
        session_id: "ses_a",
        resume: { stream_id: "one", seq: 100 },
        follows: { topic_a: 1 },
      }),
      stateEntry({
        session_id: "ses_a",
        resume: { stream_id: "one", seq: 150 },
        gap_floor: 100,
      }),
    ];
    const snap = consumerSnapshot(entries, "ses_a");
    expect(snap).toBeDefined();
    expect(snap!.resume!.seq).toBe(150);
    expect(snap!.gap_floor).toBe(100);
    expect(snap!.follows).toEqual({ topic_a: 1 });
  });

  test("returns undefined for a different session", () => {
    const entries = [
      stateEntry({
        session_id: "ses_other",
        resume: { stream_id: "one", seq: 150 },
        follows: {},
      }),
    ];
    expect(consumerSnapshot(entries, "ses_a")).toBeUndefined();
  });

  test("returns undefined for empty entries", () => {
    expect(consumerSnapshot([], "ses_a")).toBeUndefined();
  });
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

test("a skill-prompt with matching noticeId does not acknowledge a saved Envoy gap", () => {
  const noticeId = "gap-uuid-1";
  const skillPrompt = {
    type: "custom_message",
    customType: "skill-prompt",
    content: "run this skill",
    details: { localNotice: true, noticeId },
  };
  const envoyRow = {
    type: "custom_message",
    customType: ENVOY_MESSAGE,
    content: "envoy:\n  message: Some messages may be missing.",
    details: { ...LOCAL_ENVOY_NOTICE, noticeId },
  };
  const withSkill = replayNotices([skillPrompt]);
  expect(withSkill.gapNoticeIds.has(noticeId)).toBe(false);
  const withEnvoy = replayNotices([envoyRow]);
  expect(withEnvoy.gapNoticeIds.has(noticeId)).toBe(true);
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
