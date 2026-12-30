import { expect, test } from "bun:test";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { noticeIdentity } from "@legion/envoy-client/host/record-runtime";
import { type ConfirmedHostRecords, hostRecord } from "@legion/envoy-client/host/records";
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { ConfirmedJournal, earlierRow, type JournalRow } from "../test/confirmed-host";
import { useRecordedRows } from "../test/recorded-rows";
import { createEntryRecords, type RecordHost } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";

useRecordedRows();

const BEGUN = { firstUpgradedAt: 0, checkpoint: { sources: [] } } as const;

function storeOver(journal: ConfirmedJournal): ConfirmedHostRecords {
  const host: RecordHost = {
    appendEntry: (customType, data) => void journal.append("custom", { customType, data }),
  };
  const manager = {
    ensureOnDisk: async () => undefined,
    flushSyncThenConfirm: () => journal.save(),
    getEntries: () => [...journal.rows],
    getLeafId: () => journal.branch().at(-1)?.id ?? null,
    getSessionId: () => journal.sessionId,
  } as unknown as SessionContext["sessionManager"];
  return createEntryRecords(host, manager).store;
}

test("a card that stands for two notices is found by the id of each, and by no other", async () => {
  const journal = new ConfirmedJournal();
  const { sessionId } = journal;
  const notice = (eventId: string) =>
    noticeIdentity(sessionId, eventId, "Messages may be missing.");
  journal.append("custom_message", {
    customType: ENVOY_MESSAGE,
    content: "envoy:",
    display: true,
    details: { envoyIdentity: { ...notice("gap:a"), moreEventIds: ["gap:b"] } },
  });
  await journal.save();
  const store = storeOver(journal);
  const kindOf = async (identity: HandledIdentity) =>
    (await store.findRow({ sessionId, journalId: sessionId }, identity)).kind;
  expect(await kindOf(notice("gap:a"))).toBe("found");
  expect(await kindOf(notice("gap:b"))).toBe("found");
  expect(await kindOf(notice("gap:c"))).toBe("absent");
  expect(await kindOf({ ...notice("gap:c"), moreEventIds: ["gap:b"] })).toBe("found");
});

recordsConformance({
  name: "Oh My Pi entries on a stand-in journal",
  implementation: "deterministic-test-store",
  family: "entries",
  async create() {
    const down = new Error("the journal's store did not answer");
    let journal = new ConfirmedJournal();
    let unread = false;
    const { sessionId } = journal;
    const binding = { sessionId, journalId: sessionId };
    const host: RecordHost = {
      appendEntry: (customType, data) => void journal.append("custom", { customType, data }),
    };
    const over = (listed: () => readonly JournalRow[]): ConfirmedHostRecords => {
      const manager = {
        ensureOnDisk: async () => undefined,
        flushSyncThenConfirm: () => journal.save(),
        getEntries: () => [...listed()],
        getLeafId: () => journal.branch().at(-1)?.id ?? null,
        getSessionId: () => journal.sessionId,
        isHistoryLoaded: () => !unread,
        loadHistory: () => Promise.reject(down),
      } as unknown as SessionContext["sessionManager"];
      return createEntryRecords(host, manager).store;
    };
    return {
      binding,
      open: () => {
        journal = journal.reopened();
        return over(() => journal.rows);
      },
      activeSlice: () => over(() => journal.branch()),
      show: async (identity, saved) => {
        const content = `envoy:\n  id: ${identity.eventId}`;
        const row = journal.append("custom_message", {
          customType: ENVOY_MESSAGE,
          content,
          display: true,
          details: { envoyIdentity: identity },
        });
        if (saved) await journal.save();
        else journal.fail(down);
        return {
          row: {
            binding,
            journal: { journalId: sessionId, incarnation: sessionId },
            location: { kind: "entry", entryId: row.id, ordinal: journal.rows.length - 1 },
          },
        };
      },
      saveRows: async () => journal.fail(undefined),
      hideRows: async () => journal.leaveBranch(),
      loseRecords: async () => {
        const kept = journal.rows.filter(({ customType }) => customType !== HOST_RECORD_ENTRY);
        journal.rows.splice(0, journal.rows.length, ...kept);
      },
      outage: (operation) => {
        unread = operation === "read" || operation === "findRow";
        journal.fail(operation === "confirmRow" || operation === "append" ? down : undefined);
      },
      injectRaw: (line) => {
        journal.append("custom", { customType: HOST_RECORD_ENTRY, data: { records: [line] } });
        return journal.save();
      },
      copyRecords: (records) => {
        journal.append("custom", { customType: HOST_RECORD_ENTRY, data: { records } });
        return journal.save();
      },
      rebind: async () => {
        journal.leave();
        journal = new ConfirmedJournal([], "ses_rebound");
      },
      close: async () => undefined,
    };
  },
});

for (const [name, line] of [
  ["a card", "card"],
  ["a person's words", "typed"],
] as const) {
  repeatLineConformance({
    name: `Oh My Pi, ${name}`,
    line,
    async create() {
      let journal = new ConfirmedJournal();
      const { sessionId } = journal;
      const binding = { sessionId, journalId: sessionId };
      return {
        binding,
        async leave(identity, content, at) {
          const rows =
            line === "card"
              ? [
                  earlierRow(
                    "custom_message",
                    {
                      customType: ENVOY_MESSAGE,
                      content,
                      display: true,
                      details: { envoyIdentity: identity },
                    },
                    at
                  ),
                ]
              : [
                  earlierRow(
                    "custom",
                    {
                      customType: HOST_RECORD_ENTRY,
                      data: {
                        records: [
                          hostRecord(binding, "initialization", BEGUN, at),
                          hostRecord(
                            binding,
                            "acceptance-attempt",
                            { identity, acceptedAt: at },
                            at
                          ),
                        ],
                      },
                    },
                    at
                  ),
                  earlierRow(
                    "message",
                    {
                      message: {
                        role: "user",
                        content: [{ type: "text", text: "Where is the dashboard?" }],
                        tag: identity.person?.id,
                        timestamp: at,
                      },
                    },
                    at
                  ),
                ];
          journal = new ConfirmedJournal(rows, sessionId);
        },
        open: () => storeOver(journal),
      };
    },
  });
}
