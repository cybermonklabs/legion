import { expect, test } from "bun:test";
import type { Binding, HostRecord } from "@legion/envoy-client/host/records";
import { hostRecord } from "@legion/envoy-client/host/records";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { ConfirmedJournal } from "../test/confirmed-host";
import { useExtensionHarness } from "../test/extension-harness";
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

function rawRelayPosition(
  binding: Binding,
  overrides: Record<string, unknown>,
  id = "raw-gap-position"
): HostRecord {
  return {
    format: 1,
    required: true,
    ...binding,
    id,
    recordedAt: Date.now(),
    kind: "relay-position",
    payload: {
      consumer: "gap-stream",
      sequence: 42,
      follows: { "topic-a": Date.now() - 1000 },
      ...overrides,
    },
  } as HostRecord;
}

test("gap fields survive a journal round-trip through storeOver and are recovered by savedFollows", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };
  const record = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "gap-stream",
      sequence: 77,
      follows: { "topic-a": Date.now() - 5000 },
      gap_floor: 150,
      gap_pending: true,
      gap_notice_id: "notice-round-trip",
    },
    Date.now()
  );

  const store = storeOver(journal);
  const written = await store.append(binding, [record]);
  expect(written.kind).toBe("committed");

  const reopened = journal.reopened();
  expect(reopened.rows.length).toBeGreaterThan(0);

  const restored = storeOver(reopened);
  const view = await restored.read(binding);
  if (view.kind !== "found") throw new Error(`Expected found view, got ${view.kind}`);

  const { position } = savedFollows(view.value);
  expect(position).toBeDefined();
  expect(position?.resume).toEqual({ stream_id: "gap-stream", seq: 77 });
  expect(position?.gap_floor).toBe(150);
  expect(position?.gap_pending).toBe(true);
  expect(position?.gap_notice_id).toBe("notice-round-trip");
});

test("gap fields absent from a relay-position record survive the round-trip as undefined", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };
  const record = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "no-gap-stream",
      sequence: 10,
      follows: { "topic-b": Date.now() },
    },
    Date.now()
  );

  const store = storeOver(journal);
  const written = await store.append(binding, [record]);
  expect(written.kind).toBe("committed");

  const reopened = journal.reopened();
  const restored = storeOver(reopened);
  const view = await restored.read(binding);
  if (view.kind !== "found") throw new Error(`Expected found view, got ${view.kind}`);

  const { position } = savedFollows(view.value);
  expect(position).toBeDefined();
  expect(position?.resume).toEqual({ stream_id: "no-gap-stream", seq: 10 });
  expect(position?.gap_floor).toBeUndefined();
  expect(position?.gap_pending).toBeUndefined();
  expect(position?.gap_notice_id).toBeUndefined();
});

test("gap_floor: string instead of number is rejected as unavailable on reopen", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };

  const store = storeOver(journal);
  const valid = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "s1",
      sequence: 1,
      follows: { t: Date.now() },
    },
    Date.now()
  );
  expect((await store.append(binding, [valid])).kind).toBe("committed");

  journal.append("custom", {
    customType: HOST_RECORD_ENTRY,
    data: {
      records: [rawRelayPosition(binding, { gap_floor: "not-a-number" }, "bad-floor")],
    },
  });

  const reopened = journal.reopened("all");
  const damaged = storeOver(reopened);
  const view = await damaged.read(binding);
  expect(view.kind).toBe("unavailable");
  if (view.kind === "unavailable") {
    expect(view.reason).toContain("Invalid relay-position host record");
  }
});

test("gap_pending: number instead of boolean is rejected as unavailable on reopen", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };

  const store = storeOver(journal);
  const valid = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "s1",
      sequence: 1,
      follows: { t: Date.now() },
    },
    Date.now()
  );
  expect((await store.append(binding, [valid])).kind).toBe("committed");

  journal.append("custom", {
    customType: HOST_RECORD_ENTRY,
    data: {
      records: [rawRelayPosition(binding, { gap_pending: 1 }, "bad-pending")],
    },
  });

  const reopened = journal.reopened("all");
  const damaged = storeOver(reopened);
  const view = await damaged.read(binding);
  expect(view.kind).toBe("unavailable");
  if (view.kind === "unavailable") {
    expect(view.reason).toContain("Invalid relay-position host record");
  }
});

test("gap_notice_id: number instead of string is rejected as unavailable on reopen", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };

  const store = storeOver(journal);
  const valid = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "s1",
      sequence: 1,
      follows: { t: Date.now() },
    },
    Date.now()
  );
  expect((await store.append(binding, [valid])).kind).toBe("committed");

  journal.append("custom", {
    customType: HOST_RECORD_ENTRY,
    data: {
      records: [rawRelayPosition(binding, { gap_notice_id: 42 }, "bad-notice-id")],
    },
  });

  const reopened = journal.reopened("all");
  const damaged = storeOver(reopened);
  const view = await damaged.read(binding);
  expect(view.kind).toBe("unavailable");
  if (view.kind === "unavailable") {
    expect(view.reason).toContain("Invalid relay-position host record");
  }
});

test("gap_floor: negative number is rejected as unavailable on reopen", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };

  journal.append("custom", {
    customType: HOST_RECORD_ENTRY,
    data: {
      records: [rawRelayPosition(binding, { gap_floor: -1 }, "negative-floor")],
    },
  });

  const reopened = journal.reopened("all");
  const damaged = storeOver(reopened);
  const view = await damaged.read(binding);
  expect(view.kind).toBe("unavailable");
  if (view.kind === "unavailable") {
    expect(view.reason).toContain("Invalid relay-position host record");
  }
});

test("valid gap fields in a raw-injected record pass on reopen", async () => {
  const journal = new ConfirmedJournal();
  const binding: Binding = { sessionId: journal.sessionId, journalId: journal.journalId };

  journal.append("custom", {
    customType: HOST_RECORD_ENTRY,
    data: {
      records: [
        rawRelayPosition(
          binding,
          { gap_floor: 50, gap_pending: false, gap_notice_id: "notice-ok" },
          "valid-raw"
        ),
      ],
    },
  });

  const reopened = journal.reopened("all");
  const store = storeOver(reopened);
  const view = await store.read(binding);
  expect(view.kind).toBe("found");
  if (view.kind === "found") {
    const { position } = savedFollows(view.value);
    expect(position?.gap_floor).toBe(50);
    expect(position?.gap_pending).toBe(false);
    expect(position?.gap_notice_id).toBe("notice-ok");
  }
});
