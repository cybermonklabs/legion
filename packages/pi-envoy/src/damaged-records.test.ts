import { expect, test } from "bun:test";
import type { HostRecord, RecordView, Unavailable } from "@legion/envoy-client/host/records";
import { recordsOutage } from "@legion/envoy-client/host/records-outage";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  RECORDED_STREAM,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { createEntryRecords, type RecordHost } from "./host-records";

useExtensionHarness();

function storeOver(journal: ConfirmedJournal) {
  const host: RecordHost = {
    appendEntry: (customType, data) => void journal.append("custom", { customType, data }),
  };
  const manager = {
    ensureOnDisk: async () => undefined,
    flushSyncThenConfirm: () => journal.save(),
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

test("of two records that each are saved only where nobody has, one is saved, also before the first is on disk", async () => {
  const journal = new ConfirmedJournal();
  const binding = { sessionId: journal.sessionId, journalId: journal.journalId };
  const store = storeOver(journal);
  const starts = ({ records }: RecordView) =>
    records.flatMap(({ record }) => (record?.id.startsWith("start") ? [record.id] : []));
  const answers = await Promise.all(
    ["start-1", "start-2"].map((id) =>
      store.appendIf(
        binding,
        [
          {
            format: 1,
            required: true,
            ...binding,
            id,
            recordedAt: 1,
            kind: "relay-position",
            payload: { consumer: id, sequence: 1 },
          },
        ],
        (view) => starts(view).length === 0
      )
    )
  );
  expect(answers.map(({ kind }) => kind)).toEqual(["committed", "refused"]);
  const saved = await store.read(binding);
  expect(saved.kind === "found" && starts(saved.value)).toEqual(["start-1"]);
});

test("a broken record in the conversation's journal is told without the way out that removes a file of records", async () => {
  const journal = new ConfirmedJournal();
  const binding = { sessionId: journal.sessionId, journalId: journal.journalId };
  const record = {
    format: 1,
    required: true,
    ...binding,
    id: "position-broken",
    recordedAt: 1,
    kind: "relay-position",
    payload: { consumer: "consumer" },
  };
  journal.append("custom", { customType: HOST_RECORD_ENTRY, data: { records: [record] } });
  const read = await storeOver(journal).read(binding);
  if (read.kind !== "unavailable") throw new Error("the broken record was read");

  const told = (answer: Unavailable) => {
    const lines: string[] = [];
    const outage = recordsOutage({
      show: (line) => lines.push(line),
      stopping: () => false,
      now: () => 120_000,
    });
    outage.openRefused(answer, "the journal", 0);
    return lines;
  };
  const { reason } = read;
  expect(told(read)).toEqual(told({ kind: "unavailable", reason }));
  expect(told(read)).not.toEqual(told({ kind: "unavailable", reason, damaged: true }));
});

test("a card that Oh My Pi drops during its save does not count as saved, though a later line is still the last", async () => {
  const journal = new ConfirmedJournal();
  const binding = { sessionId: journal.sessionId, journalId: journal.journalId };
  const identity = { sessionId: journal.sessionId, source: "github", eventId: "evt-dropped" };
  const card = journal.append("custom_message", {
    customType: "envoy-message",
    content: "words",
    details: { envoyIdentity: identity },
  });
  const later = journal.append("message", { message: { role: "user", content: "later" } });
  const store = storeOver(journal);
  const found = await store.findRow(binding, identity);
  if (found.kind !== "found") throw new Error("the card's line was not found");

  const save = journal.save.bind(journal);
  journal.save = async () => {
    const at = journal.rows.indexOf(card);
    if (at !== -1) journal.rows.splice(at, 1);
    await save();
  };
  expect((await store.confirmRow(binding, found.value)).kind).toBe("unavailable");
  expect(journal.rows.at(-1)).toBe(later);
});

test(
  "a saved position that owes a message with an unreadable time lets the session start and take its mail",
  inRow(async () => {
    const journal = new ConfirmedJournal();
    const before = await bootRecordedHost("position-before", journal);
    await before.kill();
    const kept = journal.reopened("all");
    const topic = "notifications.team.deploys";
    const ended = Date.now() - 60_000;
    const position: HostRecord = {
      format: 1,
      required: true,
      sessionId: kept.sessionId,
      journalId: kept.journalId,
      id: "position-damaged",
      recordedAt: ended,
      kind: "relay-position",
      payload: {
        consumer: RECORDED_STREAM,
        sequence: 4,
        follows: { [topic]: ended - 60_000 },
        ended: { [topic]: ended },
        drain: { owed: [{ seq: 5, subject: topic, stored_at: "not a time" }] },
      },
    };
    kept.append("custom", { customType: HOST_RECORD_ENTRY, data: { records: [position] } });

    const host = await bootRecordedHost("position-damaged", kept);
    const inbox = host.relay(6, sessionMail("after"));
    await until(
      "the host to settle the frame",
      rowProbe(() => host.settled(inbox).length > 0)
    );
    expect(host.settled(inbox)).toEqual(["done"]);
    expect(host.shown("words after")).toHaveLength(1);
    expect(host.shown("Envoy inbound")).toEqual([]);
  })
);
