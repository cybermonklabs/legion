import { expect, test } from "bun:test";
import type { HostRecord } from "@legion/envoy-client/host/records";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { ConfirmedJournal, confirmCalls } from "../test/confirmed-host";
import { createEntryRecords, type RecordHost } from "./host-records";

function storeOver(journal: ConfirmedJournal) {
  const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
  const sendMessageConfirmed = () => {
    throw new Error("the store sends no message");
  };
  const host = { appendEntryConfirmed, sendMessageConfirmed } as unknown as RecordHost;
  const manager = {
    ...confirming,
    getEntries: () => [...journal.rows],
    getLeafId: () => journal.rows.at(-1)?.id ?? null,
    getSessionId: () => journal.sessionId,
  } as unknown as SessionContext["sessionManager"];
  return createEntryRecords(host, manager).store;
}

test.each([
  ["no data", undefined],
  ["data without records", {}],
  ["records that are no list", { records: "position-1" }],
])(
  "an entry of records that holds %s cannot be read, and is never passed over as absent",
  async (_held, data) => {
    const journal = new ConfirmedJournal();
    const binding = { sessionId: journal.sessionId, journalId: journal.journalId };
    const position = (sequence: number): HostRecord => ({
      format: 1,
      required: true,
      ...binding,
      id: `position-${sequence}`,
      recordedAt: 1,
      kind: "relay-position",
      payload: { consumer: "consumer", sequence },
    });
    const identity = { sessionId: journal.sessionId, source: "agent", eventId: "evt-lost" };
    const before = storeOver(journal);
    expect((await before.append(binding, [position(1)])).kind).toBe("committed");
    expect((await before.findRow(binding, identity)).kind).toBe("absent");

    journal.append("custom", { customType: HOST_RECORD_ENTRY, data });
    const damaged = journal.reopened("all");
    const store = storeOver(damaged);
    expect((await store.read(binding)).kind).toBe("unavailable");
    expect((await store.findRow(binding, identity)).kind).toBe("unavailable");
    expect((await store.append(binding, [position(2)])).kind).toBe("unavailable");
    expect(damaged.rows).toHaveLength(journal.rows.length);
  }
);
