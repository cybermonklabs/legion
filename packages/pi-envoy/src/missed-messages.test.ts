import { describe, expect, test } from "bun:test";
import { CONSUMER_STATE_ENTRY, consumerSnapshot, writtenCardIdentity } from "./missed-messages";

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
