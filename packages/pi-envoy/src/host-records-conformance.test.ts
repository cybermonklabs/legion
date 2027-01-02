import { describe, expect, test } from "bun:test";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { noticeIdentity } from "@legion/envoy-client/host/record-runtime";
import {
  type ConfirmedHostRecords,
  type HostRead,
  hostRecord,
} from "@legion/envoy-client/host/records";
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { ConfirmedJournal, earlierRow, type JournalRow } from "../test/confirmed-host";
import { useRecordedRows } from "../test/recorded-rows";
import {
  createEntryRecords,
  type JournalSurvey,
  type RecordHost,
  type RecordSlicing,
} from "./host-records";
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

describe("the records' read of a journal that grows", () => {
  const notice = (journal: ConfirmedJournal, eventId: string) =>
    noticeIdentity(journal.sessionId, eventId, "Messages may be missing.");
  const cardFields = (journal: ConfirmedJournal, eventId: string) => ({
    customType: ENVOY_MESSAGE,
    content: "envoy:",
    display: true,
    details: { envoyIdentity: notice(journal, eventId) },
  });
  const card = (journal: ConfirmedJournal, eventId: string): JournalRow =>
    journal.append("custom_message", cardFields(journal, eventId));
  const unlisted = (journal: ConfirmedJournal, eventId: string): JournalRow =>
    earlierRow("custom_message", cardFields(journal, eventId), Date.now());
  const longJournal = (): ConfirmedJournal => {
    const journal = new ConfirmedJournal();
    for (let turn = 0; turn < 1_000; turn += 1) journal.append("message", { turn });
    return journal;
  };

  function pausingAt(slice: number, step: number) {
    const paused = Promise.withResolvers<void>();
    const resumed = Promise.withResolvers<void>();
    let slices = 0;
    const slicing: RecordSlicing = {
      slice: () => {
        const isChosen = ++slices === slice;
        let steps = 0;
        return {
          get spent() {
            steps += 1;
            return isChosen && steps === step;
          },
          next: () => {
            paused.resolve();
            return resumed.promise;
          },
        };
      },
      yielded: () => undefined,
      stopped: () => false,
    };
    return { slicing, paused, resumed };
  }

  function readingOver(
    journal: ConfirmedJournal,
    {
      slicing,
      viewless = false,
    }: { readonly slicing?: RecordSlicing; readonly viewless?: boolean } = {}
  ) {
    let reads = 0;
    let copies = 0;
    let listed = journal.rows;
    let leaf: string | undefined;
    let saving = (): void => undefined;
    const views = new WeakMap<JournalRow[], JournalRow[]>();
    const viewOf = (rows: JournalRow[]): JournalRow[] => {
      const known = views.get(rows);
      if (known !== undefined) return known;
      const view = new Proxy(rows, {
        get(target, key, receiver) {
          if (typeof key === "string" && /^\d+$/.test(key)) reads += 1;
          return Reflect.get(target, key, receiver);
        },
      });
      views.set(rows, view);
      return view;
    };
    const host: RecordHost = {
      appendEntry: (customType, data) => void journal.append("custom", { customType, data }),
    };
    const manager = {
      ensureOnDisk: async () => undefined,
      flushSyncThenConfirm: () => {
        const during = saving;
        saving = () => undefined;
        during();
        return journal.save();
      },
      getEntries: () => {
        copies += 1;
        return [...listed];
      },
      ...(viewless ? {} : { getEntriesView: () => viewOf(listed) }),
      getLeafId: () => leaf ?? listed.at(-1)?.id ?? null,
      getSessionId: () => journal.sessionId,
    } as unknown as SessionContext["sessionManager"];
    const records = createEntryRecords(host, manager, slicing);
    const rowOf = async (eventId: string) =>
      await records.store.findRow(records.binding, notice(journal, eventId));
    return {
      records,
      rowOf,
      kindOf: async (eventId: string) => (await rowOf(eventId)).kind,
      reads: () => reads,
      copies: () => copies,
      list: (rows: JournalRow[]) => {
        listed = rows;
      },
      keepLeaf: (id: string) => {
        leaf = id;
      },
      whileSaving: (during: () => void) => {
        saving = during;
      },
    };
  }

  test("a read after each card reads only the entries added since the read before it, and copies no whole journal", async () => {
    const journal = longJournal();
    card(journal, "gap:0");
    await journal.save();
    const reading = readingOver(journal);
    expect(await reading.kindOf("gap:0")).toBe("found");
    const first = reading.reads();
    for (let n = 1; n <= 12; n += 1) {
      card(journal, `gap:${n}`);
      await journal.save();
      expect(await reading.kindOf(`gap:${n}`)).toBe("found");
    }

    expect(first).toBeGreaterThanOrEqual(1_001);
    expect(reading.reads() - first).toBeLessThan(12 * 10);
    expect(reading.copies()).toBe(0);
  });

  test.each([
    [
      "was rolled back and grew again",
      (journal: ConfirmedJournal) => {
        journal.rows.splice(journal.rows.length - 1);
        for (let turn = 0; turn < 3; turn += 1) journal.append("message", { turn });
        card(journal, "gap:new");
      },
    ],
    [
      "kept its length and changed its last entry",
      (journal: ConfirmedJournal) => {
        const swapped = card(journal, "gap:new");
        journal.rows.pop();
        journal.rows[journal.rows.length - 1] = swapped;
      },
    ],
  ] as const)(
    "a read after the journal %s reads it again from the start",
    async (_what, change) => {
      const journal = longJournal();
      card(journal, "gap:kept");
      card(journal, "gap:gone");
      await journal.save();
      const reading = readingOver(journal);
      expect(await reading.kindOf("gap:gone")).toBe("found");
      change(journal);
      await journal.save();

      expect(await reading.kindOf("gap:kept")).toBe("found");
      expect(await reading.kindOf("gap:gone")).toBe("absent");
      expect(await reading.kindOf("gap:new")).toBe("found");
      expect(reading.copies()).toBe(0);
    }
  );

  const stagedJournal = async () => {
    const journal = longJournal();
    journal.append("custom", { customType: "probe-receipt", data: { value: "staged" } });
    card(journal, "gap:staged");
    journal.append("message", { turn: "tail" });
    await journal.save();
    const replaced = [...journal.rows];
    replaced.splice(
      1_000,
      2,
      earlierRow(
        "custom",
        { customType: "probe-receipt", data: { value: "replacement" } },
        Date.now()
      ),
      unlisted(journal, "gap:replacement")
    );
    return { journal, replaced };
  };

  test("a read after the host lists a new journal whose length, last entry and leaf stayed while two entries before them changed reads it again from the start", async () => {
    const { journal, replaced } = await stagedJournal();
    const reading = readingOver(journal);
    const staged = await reading.rowOf("gap:staged");
    if (staged.kind !== "found") throw new Error(staged.kind);
    reading.list(replaced);

    const replacement = await reading.kindOf("gap:replacement");
    const confirmed = await reading.records.store.confirmRow(reading.records.binding, staged.value);
    const saved = await reading.records.savedEntry("probe-receipt", { value: "replacement" });
    expect({ replacement, staged: confirmed.kind, saved: saved.kind }).toEqual({
      replacement: "found",
      staged: "absent",
      saved: "found",
    });
    expect(reading.copies()).toBe(0);
  });

  test("on a host without the live view, a confirmation after such a change never answers found, and the reads after it read the new journal", async () => {
    const { journal, replaced } = await stagedJournal();
    const reading = readingOver(journal, { viewless: true });
    const staged = await reading.rowOf("gap:staged");
    if (staged.kind !== "found") throw new Error(staged.kind);
    reading.list(replaced);

    const { binding, store } = reading.records;
    const confirmed = await store.confirmRow(binding, staged.value);
    const again = await store.confirmRow(binding, staged.value);
    const saved = await reading.records.savedEntry("probe-receipt", { value: "replacement" });
    const replacement = await reading.kindOf("gap:replacement");
    expect({ staged: confirmed.kind, again: again.kind, saved: saved.kind, replacement }).toEqual({
      staged: "unavailable",
      again: "absent",
      saved: "found",
      replacement: "found",
    });
  });

  test.each([
    [
      "was rolled back in its own list",
      (journal: ConfirmedJournal) => void journal.rows.pop(),
      "absent",
    ],
    [
      "was rolled back into a new list",
      (journal: ConfirmedJournal, list: (rows: JournalRow[]) => void) =>
        list(journal.rows.slice(0, -1)),
      "absent",
    ],
    [
      "changed its last entry in its own list",
      (journal: ConfirmedJournal) => {
        journal.rows[journal.rows.length - 1] = unlisted(journal, "gap:new");
      },
      "found",
    ],
    [
      "changed its last entry in a new list",
      (journal: ConfirmedJournal, list: (rows: JournalRow[]) => void) =>
        list([...journal.rows.slice(0, -1), unlisted(journal, "gap:new")]),
      "found",
    ],
  ] as const)(
    "a read whose active leaf stayed where it was after the journal %s finds the change",
    async (_what, change, added) => {
      const journal = longJournal();
      const leaf = journal.rows.at(-1);
      if (leaf === undefined) throw new Error("the journal has no entries");
      card(journal, "gap:gone");
      await journal.save();
      const reading = readingOver(journal);
      reading.keepLeaf(leaf.id);
      expect(await reading.kindOf("gap:gone")).toBe("found");
      change(journal, reading.list);

      expect({
        gone: await reading.kindOf("gap:gone"),
        added: await reading.kindOf("gap:new"),
      }).toEqual({
        gone: "absent",
        added,
      });
      expect(reading.copies()).toBe(0);
    }
  );

  test("a read that pauses steps through the entries it took before the pause, and the read after it finds a rollback made meanwhile", async () => {
    const journal = longJournal();
    card(journal, "gap:kept");
    card(journal, "gap:gone");
    await journal.save();
    const { slicing, paused, resumed } = pausingAt(1, 500);
    const reading = readingOver(journal, { slicing });
    const before = reading.kindOf("gap:gone");
    await paused.promise;
    journal.rows.splice(300);
    card(journal, "gap:new");
    for (let turn = 0; turn < 300; turn += 1) journal.append("message", { turn });
    await journal.save();
    resumed.resolve();

    expect(await before).toBe("found");
    expect(await reading.kindOf("gap:new")).toBe("found");
    expect(await reading.kindOf("gap:gone")).toBe("absent");
  });

  test.each([
    [
      "lists a new journal",
      (journal: ConfirmedJournal, list: (rows: JournalRow[]) => void, added: JournalRow[]): void =>
        list([...journal.rows.slice(0, 1), ...added]),
      { entries: ["turn 0", "turn 1", "gap:new"], cards: ["gap:new"] },
    ],
    [
      "grows its list",
      (journal: ConfirmedJournal, _list: (rows: JournalRow[]) => void, added: JournalRow[]): void =>
        void journal.rows.push(...added),
      { entries: ["turn 0", "gap:old", "turn 1", "gap:new"], cards: ["gap:old", "gap:new"] },
    ],
  ] as const)(
    "a survey answers with the entries and the cards of the walk that answered it, when the host %s and the next walk pauses before the survey takes its answer",
    async (_what, change, next) => {
      const journal = new ConfirmedJournal();
      const turn = journal.append("message", { turn: 0 });
      const old = card(journal, "gap:old");
      await journal.save();
      const nextTurn = earlierRow("message", { turn: 1 }, Date.now());
      const added = unlisted(journal, "gap:new");
      const names = new Map<unknown, string>([
        [turn, "turn 0"],
        [old, "gap:old"],
        [nextTurn, "turn 1"],
        [added, "gap:new"],
      ]);
      const named = (read: HostRead<JournalSurvey>) =>
        read.kind === "found"
          ? {
              entries: read.value.entries.map((entry) => names.get(entry)),
              cards: read.value.cards.map(({ entry }) => names.get(entry)),
            }
          : read.kind;
      const { slicing, paused, resumed } = pausingAt(2, 2);
      const reading = readingOver(journal, { slicing });
      const first = reading.records.survey();
      change(journal, reading.list, [nextTurn, added]);
      const second = reading.records.survey();
      await paused.promise;
      const surveyed = await first;
      const during = named(surveyed);
      resumed.resolve();
      const after = named(await second);

      const walked = { entries: ["turn 0", "gap:old"], cards: ["gap:old"] };
      expect({ during, kept: named(surveyed), after }).toEqual({
        during: walked,
        kept: walked,
        after: { entries: [...next.entries], cards: [...next.cards] },
      });
    }
  );

  test.each([
    ["the live view", false],
    ["a host without the live view", true],
  ] as const)(
    "on %s, a card whose line the host no longer lists at its place, with the same length, last entry and leaf, is not shown, and the next read walks the journal again",
    async (_host, viewless) => {
      const { journal, replaced } = await stagedJournal();
      const reading = readingOver(journal, { viewless });
      expect(await reading.kindOf("gap:staged")).toBe("found");
      reading.list(replaced);

      const lookup = await reading.rowOf("gap:staged");
      const effect =
        lookup.kind === "found" ? (await reading.records.effectOf(lookup.value)).kind : "absent";
      expect({ effect, after: await reading.kindOf("gap:staged") }).toEqual({
        effect: "absent",
        after: "absent",
      });
      if (!viewless) expect(reading.copies()).toBe(0);
    }
  );

  test.each([
    ["the live view", false],
    ["a host without the live view", true],
  ] as const)(
    "on %s, a confirmation whose walk after the save pauses while the host stops listing the row does not answer found",
    async (_host, viewless) => {
      const journal = new ConfirmedJournal();
      const turn = journal.append("message", { turn: 0 });
      card(journal, "gap:removed");
      await journal.save();
      const { slicing, paused, resumed } = pausingAt(2, 1);
      const reading = readingOver(journal, { slicing, viewless });
      const row = await reading.rowOf("gap:removed");
      if (row.kind !== "found") throw new Error(row.kind);
      const { binding, store } = reading.records;
      reading.whileSaving(() => void journal.append("message", { turn: 1 }));
      const confirming = store.confirmRow(binding, row.value);
      await paused.promise;
      reading.list([turn, ...journal.rows.slice(2)]);
      resumed.resolve();

      const during = await confirming;
      const after = await store.confirmRow(binding, row.value);
      expect({ during: during.kind, after: after.kind }).toEqual({
        during: "unavailable",
        after: "absent",
      });
    }
  );

  test("the effect of a row whose entry has no id is absent once the journal lists no entry at its place", async () => {
    const journal = new ConfirmedJournal();
    const turn = journal.append("message", { turn: 0 });
    journal.rows.push({
      ...unlisted(journal, "gap:idless"),
      id: undefined,
    } as unknown as JournalRow);
    await journal.save();
    const reading = readingOver(journal);
    const row = await reading.rowOf("gap:idless");
    if (row.kind !== "found") throw new Error(row.kind);
    reading.list([turn]);

    expect((await reading.records.effectOf(row.value)).kind).toBe("absent");
  });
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
        getLeafId: () => {
          if (unread) throw down;
          return journal.branch().at(-1)?.id ?? null;
        },
        getSessionId: () => journal.sessionId,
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
