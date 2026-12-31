import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { hostRecord } from "@legion/envoy-client/host/records";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { createEntryRecords } from "./host-records";

const SESSION = "ses_taken";
const MESSAGE = "019c0000-0000-7000-8000-00000000a001";
const AT = Date.UTC(2026, 11, 30, 12);

afterEach(() => {
  setSystemTime();
});

const attempt = (number: number): HandledIdentity => ({
  sessionId: SESSION,
  source: "dispatch",
  eventId: `event-${number}`,
  person: {
    resource: "message",
    id: MESSAGE,
    target: `session:${SESSION}`,
    mode: "steer",
    attempt: number,
  },
});

const binding = { sessionId: SESSION, journalId: SESSION };

const accepted = (number: number) => ({
  type: "custom",
  customType: HOST_RECORD_ENTRY,
  id: `accepted-${number}`,
  data: {
    records: [
      hostRecord(binding, "acceptance-attempt", { identity: attempt(number), acceptedAt: AT }, AT),
    ],
  },
});

const line = {
  type: "message",
  id: "line",
  message: { role: "user", content: "Where is the dashboard?", tag: MESSAGE, timestamp: AT },
};

test("the attempt Dispatch gave the session owns its typed line for the duplicate window, and the session lets that answer go after it", async () => {
  setSystemTime(new Date(AT));
  const clock = spyOn(performance, "now").mockReturnValue(0);
  const entries = [accepted(1), accepted(2), line];
  const manager = {
    getSessionId: () => SESSION,
    getEntries: () => entries,
    ensureOnDisk: async () => undefined,
  } as unknown as SessionContext["sessionManager"];
  const records = createEntryRecords({ appendEntry: () => undefined }, manager);

  expect(await records.mayOwnLine(attempt(2))).toEqual({ kind: "found", value: true });
  records.took(attempt(1));
  expect(await records.mayOwnLine(attempt(2))).toEqual({ kind: "found", value: false });
  expect(await records.mayOwnLine(attempt(1))).toEqual({ kind: "found", value: true });

  try {
    clock.mockReturnValue(DELIVERY_DUPLICATE_WINDOW_MS - 1);
    expect(await records.mayOwnLine(attempt(2))).toEqual({ kind: "found", value: false });

    clock.mockReturnValue(DELIVERY_DUPLICATE_WINDOW_MS);
    expect(await records.mayOwnLine(attempt(2))).toEqual({ kind: "found", value: true });
  } finally {
    clock.mockRestore();
  }
});

test("T16 looks up ended subagent mail by the member's event key", async () => {
  const member = { eventId: "subagent-event", sessionId: SESSION, source: "dispatch" };
  const card = {
    content: "Subagent mail",
    customType: "envoy-message",
    details: {
      envoyIdentity: {
        endedSubagentMessages: [member],
        eventId: "notice-event",
        sessionId: SESSION,
        source: "dispatch",
      },
    },
    id: "subagent-notice",
    timestamp: "2026-06-01T00:00:00Z",
    type: "custom_message",
  };
  const manager = {
    getSessionId: () => SESSION,
    getEntries: () => [card],
    ensureOnDisk: async () => undefined,
  } as unknown as SessionContext["sessionManager"];
  const { store } = createEntryRecords({ appendEntry: () => undefined }, manager);

  expect(await store.findRow(binding, member)).toMatchObject({
    kind: "found",
    value: { location: { entryId: card.id, kind: "entry" } },
  });
  expect(await store.findRow(binding, { ...member, eventId: "unrelated" })).toEqual({
    kind: "absent",
  });
});

test("T16 a malformed ended subagent message hides no other member's event key", async () => {
  const member = { eventId: "subagent-event", sessionId: SESSION, source: "dispatch" };
  const card = {
    content: "Subagent mail",
    customType: "envoy-message",
    details: {
      envoyIdentity: {
        endedSubagentMessages: [{ eventId: 7 }, member],
        eventId: "notice-event",
        sessionId: SESSION,
        source: "dispatch",
      },
    },
    id: "subagent-notice",
    timestamp: "2026-06-01T00:00:00Z",
    type: "custom_message",
  };
  const manager = {
    getSessionId: () => SESSION,
    getEntries: () => [card],
    ensureOnDisk: async () => undefined,
  } as unknown as SessionContext["sessionManager"];
  const { store } = createEntryRecords({ appendEntry: () => undefined }, manager);

  expect(await store.findRow(binding, member)).toMatchObject({
    kind: "found",
    value: { location: { entryId: card.id, kind: "entry" } },
  });
});
