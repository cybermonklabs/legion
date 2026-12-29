import type { ConfirmedHostRecords } from "@legion/envoy-client/host/records";
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import {
  ConfirmedJournal,
  confirmCalls,
  earlierRow,
  type JournalRow,
} from "../test/confirmed-host";
import { useRecordedRows } from "../test/recorded-rows";
import { createEntryRecords, hostRecord, type RecordHost } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";

useRecordedRows();

const BEGUN = { firstUpgradedAt: 0, checkpoint: { sources: [] } } as const;

recordsConformance({
  name: "Oh My Pi entries on a stand-in journal",
  implementation: "deterministic-test-store",
  family: "entries",
  async create() {
    const down = new Error("the journal's store did not answer");
    let journal = new ConfirmedJournal();
    let unread = false;
    const { sessionId, journalId } = journal;
    const binding = { sessionId, journalId };
    const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
    const host = {
      appendEntry: () => {
        throw new Error("a confirming host saved a record without its confirmation");
      },
      appendEntryConfirmed,
      sendMessageConfirmed: () => {
        throw new Error("the store sends no message");
      },
    } as unknown as RecordHost;
    const over = (listed: () => readonly JournalRow[]): ConfirmedHostRecords => {
      const manager = {
        ...confirming,
        getEntries: () => [...listed()],
        getLeafId: () => journal.branch().at(-1)?.id ?? null,
        getSessionId: () => journal.sessionId,
        isHistoryLoaded: () => !unread,
        loadHistory: () => Promise.reject(down),
      } as unknown as SessionContext["sessionManager"];
      const { store } = createEntryRecords(host, manager);
      if (store.capability !== "confirmed") throw new Error("the stand-in host confirms nothing");
      return store;
    };
    const save = async ({ id }: JournalRow): Promise<void> => {
      await journal.confirm(journal.reference(journal.binding(), id));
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
        if (saved) await save(row);
        else journal.fail(down);
        return {
          row: {
            binding,
            journal: { journalId, incarnation: journalId },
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
      injectRaw: (line) =>
        save(
          journal.append("custom", { customType: HOST_RECORD_ENTRY, data: { records: [line] } })
        ),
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
      const { sessionId, journalId } = journal;
      const binding = { sessionId, journalId };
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
          journal = new ConfirmedJournal(rows, sessionId, journalId);
        },
        open() {
          const { appendEntryConfirmed, ...confirming } = confirmCalls(() => journal);
          const host = {
            appendEntryConfirmed,
            sendMessageConfirmed: () => {
              throw new Error("the store sends no message");
            },
          } as unknown as RecordHost;
          const manager = {
            ...confirming,
            getEntries: () => [...journal.rows],
            getLeafId: () => journal.branch().at(-1)?.id ?? null,
            getSessionId: () => sessionId,
          } as unknown as SessionContext["sessionManager"];
          const { store } = createEntryRecords(host, manager);
          if (store.capability !== "confirmed")
            throw new Error("the stand-in host confirms nothing");
          return store;
        },
      };
    },
  });
}
