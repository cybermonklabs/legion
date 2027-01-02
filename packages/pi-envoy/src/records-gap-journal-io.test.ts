import { afterAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Binding, HostRecord } from "@legion/envoy-client/host/records";
import { hostRecord, projectRecords } from "@legion/envoy-client/host/records";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { HOST_RECORD_ENTRY, hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { bootConsumer, peer, SESSION, STREAM } from "../test/consumer-delivery-session";
import { rowProbe, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { REPLAY_NOTICE_ENTRY } from "./missed-messages";

useExtensionHarness();

const fixtureDirPromise = mkdtemp(join(tmpdir(), "gap-journal-io-"));

afterAll(async () => {
  const dir = await fixtureDirPromise;
  await rm(dir, { recursive: true, force: true });
});

interface JournalRow {
  readonly id: string;
  readonly parentId: string | null;
  readonly timestamp: string;
  readonly type: string;
  readonly [field: string]: unknown;
}

function journalEntry(
  binding: Binding,
  record: HostRecord,
  parentId: string | null = null
): JournalRow {
  return {
    id: randomUUID(),
    parentId,
    timestamp: new Date().toISOString(),
    type: "custom",
    customType: HOST_RECORD_ENTRY,
    data: { records: [record] },
  };
}

function rawJournalEntry(
  rawRecord: Record<string, unknown>,
  parentId: string | null = null
): JournalRow {
  return {
    id: randomUUID(),
    parentId,
    timestamp: new Date().toISOString(),
    type: "custom",
    customType: HOST_RECORD_ENTRY,
    data: { records: [rawRecord] },
  };
}

async function writeJournal(name: string, rows: readonly JournalRow[]): Promise<string> {
  const dir = await fixtureDirPromise;
  const file = join(dir, `${name}-${randomUUID().slice(0, 8)}.jsonl`);
  const content = rows.map((row) => JSON.stringify(row)).join("\n") + "\n";
  await writeFile(file, content, "utf8");
  return file;
}

async function readJournalEntries(file: string): Promise<readonly unknown[]> {
  const text = await readFile(file, "utf8");
  return completeLines(text).map((line) => JSON.parse(line));
}

function noticeData(
  entries: readonly unknown[]
): readonly { readonly id: string; readonly content: string }[] {
  const found: { id: string; content: string }[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    const e = entry as Record<string, unknown>;
    if (e.type !== "custom" || e.customType !== REPLAY_NOTICE_ENTRY) continue;
    const data = e.data;
    if (typeof data !== "object" || data === null) continue;
    const d = data as Record<string, unknown>;
    if (typeof d.id === "string" && typeof d.content === "string") {
      found.push({ id: d.id, content: d.content });
    }
  }
  return found;
}

function writtenNoticeIds(entries: readonly unknown[]): readonly string[] {
  const ids: string[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    const e = entry as Record<string, unknown>;
    if (e.customType !== "envoy-message") continue;
    const details = e.details;
    if (typeof details !== "object" || details === null) continue;
    const id = detailNoticeId(details);
    if (id !== undefined) ids.push(id);
  }
  return ids;
}

function gapDeliveries(
  deliveries: readonly { readonly content: string }[]
): readonly { readonly content: string }[] {
  return deliveries.filter((d) => d.content.includes("no longer holds some messages"));
}

function detailNoticeId(details: unknown): string | undefined {
  if (typeof details !== "object" || details === null) return undefined;
  if (Reflect.get(details, "localNotice") !== true) return undefined;
  const identity: unknown = Reflect.get(details, "envoyIdentity");
  if (typeof identity !== "object" || identity === null) return undefined;
  const id: unknown = Reflect.get(identity, "eventId");
  return typeof id === "string" ? id : undefined;
}

function projectPosition(binding: Binding, entries: readonly unknown[]) {
  const records = entries.flatMap(
    (entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]
  );
  const projected = projectRecords(binding, records);
  if (projected.kind !== "found") return undefined;
  return savedFollows(projected.value).position;
}

test("gap fields survive a filesystem round-trip through JSONL write, disk read and savedFollows", async () => {
  const session = `ses_diskgap_${randomUUID().slice(0, 8)}`;
  const binding: Binding = { sessionId: session, journalId: session };
  const now = Date.now();

  const record = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "gap-disk-stream",
      sequence: 42,
      follows: { "topic-fs": now - 10_000 },
      gap_floor: 200,
      gap_pending: true,
      waiting_gap: { id: "next-loss", stream: "lost-stream", floor: 300 },
      gap_notice_id: "notice-disk-round-trip",
    },
    now
  );

  const file = await writeJournal("gap-round-trip", [journalEntry(binding, record)]);

  const entries = await readJournalEntries(file);
  expect(entries).toHaveLength(1);

  const extractedRecords = entries.flatMap(
    (entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]
  );
  expect(extractedRecords).toHaveLength(1);

  const projected = projectRecords(binding, extractedRecords);
  expect(projected.kind).toBe("found");
  if (projected.kind !== "found") throw new Error("projection failed");

  const { position } = savedFollows(projected.value);
  expect(position).toBeDefined();
  expect(position?.resume).toEqual({ stream_id: "gap-disk-stream", seq: 42 });
  expect(position?.gap_floor).toBe(200);
  expect(position?.gap_pending).toBe(true);
  expect(position?.waiting_gap).toEqual({ id: "next-loss", stream: "lost-stream", floor: 300 });
  expect(position?.gap_notice_id).toBe("notice-disk-round-trip");
  expect(position?.follows).toEqual({ "topic-fs": now - 10_000 });
});

test("absent gap fields read from JSONL are undefined in the recovered position", async () => {
  const session = `ses_disknogap_${randomUUID().slice(0, 8)}`;
  const binding: Binding = { sessionId: session, journalId: session };
  const now = Date.now();

  const record = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "no-gap-disk-stream",
      sequence: 5,
      follows: { "topic-plain": now },
    },
    now
  );

  const file = await writeJournal("plain-round-trip", [journalEntry(binding, record)]);

  const entries = await readJournalEntries(file);
  const records = entries.flatMap(
    (entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]
  );
  const projected = projectRecords({ sessionId: session, journalId: session }, records);
  if (projected.kind !== "found") throw new Error("projection failed");
  const { position } = savedFollows(projected.value);
  expect(position).toBeDefined();
  expect(position?.resume).toEqual({ stream_id: "no-gap-disk-stream", seq: 5 });
  expect(position?.gap_floor).toBeUndefined();
  expect(position?.gap_pending).toBeUndefined();
  expect(position?.gap_notice_id).toBeUndefined();
});

test("malformed gap_floor (string) in JSONL file is rejected by projectRecords", async () => {
  const session = `ses_diskbad_${randomUUID().slice(0, 8)}`;
  const binding: Binding = { sessionId: session, journalId: session };
  const now = Date.now();

  const rawRecord = {
    format: 1,
    required: true,
    ...binding,
    id: `bad-floor-${randomUUID().slice(0, 8)}`,
    recordedAt: now,
    kind: "relay-position",
    payload: {
      consumer: "bad-floor-stream",
      sequence: 10,
      follows: { "topic-bad": now },
      gap_floor: "not-a-number",
      gap_pending: true,
      gap_notice_id: "notice-bad-floor",
    },
  };

  const file = await writeJournal("bad-floor", [rawJournalEntry(rawRecord)]);

  const entries = await readJournalEntries(file);
  const records = entries.flatMap(
    (entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]
  );
  const projected = projectRecords(binding, records);
  expect(projected.kind).toBe("unavailable");
  if (projected.kind === "unavailable") {
    expect(projected.reason).toContain("Invalid relay-position host record");
  }
});

test("malformed gap_pending (number) in JSONL file is rejected by projectRecords", async () => {
  const session = `ses_diskbadpend_${randomUUID().slice(0, 8)}`;
  const binding: Binding = { sessionId: session, journalId: session };
  const now = Date.now();

  const rawRecord = {
    format: 1,
    required: true,
    ...binding,
    id: `bad-pending-${randomUUID().slice(0, 8)}`,
    recordedAt: now,
    kind: "relay-position",
    payload: {
      consumer: "bad-pending-stream",
      sequence: 10,
      follows: { "topic-bad-pend": now },
      gap_floor: 100,
      gap_pending: 1,
      gap_notice_id: "notice-bad-pending",
    },
  };

  const file = await writeJournal("bad-pending", [rawJournalEntry(rawRecord)]);

  const entries = await readJournalEntries(file);
  const records = entries.flatMap(
    (entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]
  );
  const projected = projectRecords(binding, records);
  expect(projected.kind).toBe("unavailable");
  if (projected.kind === "unavailable") {
    expect(projected.reason).toContain("Invalid relay-position host record");
  }
});

test("later relay-position without gap updates the position after a gap record in JSONL", async () => {
  const session = `ses_diskseq_${randomUUID().slice(0, 8)}`;
  const binding: Binding = { sessionId: session, journalId: session };
  const now = Date.now();

  const gapRecord = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "seq-stream",
      sequence: 50,
      follows: { "topic-seq": now - 60_000 },
      gap_floor: 150,
      gap_pending: true,
      gap_notice_id: "notice-seq",
    },
    now - 30_000
  );

  const laterRecord = hostRecord(
    binding,
    "relay-position",
    {
      consumer: "seq-stream",
      sequence: 55,
      follows: { "topic-seq": now - 5_000 },
      gap_floor: 150,
    },
    now
  );

  const row1 = journalEntry(binding, gapRecord);
  const row2 = journalEntry(binding, laterRecord, row1.id);
  const file = await writeJournal("later-position", [row1, row2]);

  const entries = await readJournalEntries(file);
  expect(entries).toHaveLength(2);

  const records = entries.flatMap(
    (entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]
  );
  expect(records).toHaveLength(2);

  const projected = projectRecords(binding, records);
  if (projected.kind !== "found") throw new Error("projection failed");
  const { position } = savedFollows(projected.value);
  expect(position).toBeDefined();
  expect(position?.resume).toEqual({ stream_id: "seq-stream", seq: 55 });
  expect(position?.gap_floor).toBe(150);
  expect(position?.gap_pending).toBeUndefined();
  expect(position?.gap_notice_id).toBeUndefined();
  expect(position?.follows).toEqual({ "topic-seq": now - 5_000 });
});

async function positionAfterLoss(consumer: string) {
  const session = randomUUID();
  const binding: Binding = { sessionId: session, journalId: session };
  const first = journalEntry(
    binding,
    hostRecord(
      binding,
      "relay-position",
      {
        consumer: "one",
        sequence: 150,
        follows: { topic: 1 },
        gap_floor: 150,
        gap_pending: true,
        gap_notice_id: "old-notice",
        waiting_gap: { id: "old-receipt", stream: "one", floor: 150 },
      },
      10
    )
  );
  const next = journalEntry(
    binding,
    hostRecord(
      binding,
      "relay-position",
      {
        consumer,
        sequence: 150,
        ...(consumer === "one" ? { follows: { topic: 1 }, gap_floor: 150 } : {}),
      },
      11
    ),
    first.id
  );
  const file = await writeJournal(`recovered-${consumer}`, [first, next]);
  const entries = await readJournalEntries(file);
  const records = entries.flatMap((entry) => hostRecordsFromEntry(entry) ?? []);
  expect(records).toHaveLength(2);
  const projected = projectRecords(binding, records as readonly HostRecord[]);
  if (projected.kind !== "found") throw new Error("could not reopen the relay positions");
  return savedFollows(projected.value).position;
}

test("gap fields come from the newest matching entry, not independently", async () => {
  expect(await positionAfterLoss("one")).toEqual({
    resume: { stream_id: "one", seq: 150 },
    follows: { topic: 1 },
    gap_floor: 150,
  });
});

test("stream switch clears gap state from earlier stream", async () => {
  expect(await positionAfterLoss("two")).toEqual({
    resume: { stream_id: "two", seq: 150 },
    follows: { topic: 1 },
  });
});

describe("gap notice recovery from disk", () => {
  test(
    "binding a stream keeps the notice until a row for it reaches the journal",
    inRow(async () => {
      const binding: Binding = { sessionId: SESSION, journalId: SESSION };
      const first = await bootConsumer("bind-stream", {
        losesRow: (message) => message.content.includes("no longer holds some messages"),
      });
      const inbox = first.relay(7, peer("first-bound"), { gap: true });
      await until(
        "the first frame",
        rowProbe(() => first.replies(inbox).includes("done"))
      );
      await first.tick();
      await first.stop();
      const path = await writeJournal("bind-stream", first.entries() as readonly JournalRow[]);
      const entries = await readJournalEntries(path);
      const position = projectPosition(binding, entries);
      expect(position?.resume).toEqual({ stream_id: STREAM, seq: 7 });
      expect(writtenNoticeIds(entries)).toEqual([]);
      const held = noticeData(entries);
      expect(held).toHaveLength(1);
      expect(held[0]?.id).toBe(`retention-gap:${STREAM}:6`);

      const next = await bootConsumer("bound-again", { entries });
      await next.tick();
      expect(gapDeliveries(next.fixture.deliveries)).toHaveLength(1);
      await next.stop();
      const saved = await writeJournal("bound-again", next.entries() as readonly JournalRow[]);
      const reopened = await readJournalEntries(saved);
      expect(writtenNoticeIds(reopened)).toEqual([held[0]?.id]);
      const last = await bootConsumer("bound-last", { entries: reopened });
      await last.tick();
      expect(gapDeliveries(last.fixture.deliveries)).toHaveLength(0);
      await last.stop();
    })
  );

  test(
    "a gap notice recorded in a streaming session is retold from disk with the same notice ID",
    inRow(async () => {
      const first = await bootConsumer("disk-gap-a", {
        gap: true,
        turn: "streaming",
      });
      expect(gapDeliveries(first.fixture.deliveries)).toHaveLength(0);
      await first.stop();

      const firstEntries = first.entries();
      const file = await writeJournal("disk-restart", firstEntries as readonly JournalRow[]);
      const diskEntries = await readJournalEntries(file);

      const notices = noticeData(diskEntries);
      expect(notices).toHaveLength(1);
      const savedNotice = notices[0]!;
      expect(savedNotice.id.length).toBeGreaterThan(0);
      expect(savedNotice.content).toContain("no longer holds some messages");

      const second = await bootConsumer("disk-gap-b", {
        entries: diskEntries,
      });
      await second.tick();

      const retold = gapDeliveries(second.fixture.deliveries);
      expect(retold).toHaveLength(1);

      const delivery = second.fixture.deliveries.find(
        (d) =>
          d.customType === "envoy-message" && d.content.includes("no longer holds some messages")
      )!;
      expect(delivery.display).toBe(true);
      expect(delivery.details).toEqual(
        expect.objectContaining({
          localNotice: true,
          envoyIdentity: expect.objectContaining({ eventId: savedNotice.id }),
        })
      );
      expect(delivery.options).toEqual(expect.objectContaining({ triggerTurn: false }));

      await second.tick();
      expect(gapDeliveries(second.fixture.deliveries)).toHaveLength(1);

      const inbox = second.relay(100, peer("after-disk-restart"));
      await until(
        "post-restart delivery",
        rowProbe(() => second.replies(inbox).includes("done"))
      );
      expect(second.cards("after-disk-restart")).toHaveLength(1);

      await second.stop();

      const secondEntries = second.entries();
      const secondFile = await writeJournal("disk-third", secondEntries as readonly JournalRow[]);
      const thirdDiskEntries = await readJournalEntries(secondFile);

      const thirdWrittenIds = writtenNoticeIds(thirdDiskEntries);
      expect(thirdWrittenIds).toContain(savedNotice.id);

      const third = await bootConsumer("disk-gap-c", {
        entries: thirdDiskEntries,
      });
      await third.tick();

      expect(gapDeliveries(third.fixture.deliveries)).toHaveLength(0);
      await third.stop();
    })
  );

  test(
    "stripping the replay notice entry from disk entries prevents retell while in-memory entries still hold it",
    inRow(async () => {
      const first = await bootConsumer("disk-gap-neg-a", {
        gap: true,
        turn: "streaming",
      });
      expect(gapDeliveries(first.fixture.deliveries)).toHaveLength(0);
      await first.stop();

      const firstEntries = first.entries();
      expect(noticeData(firstEntries).length).toBeGreaterThan(0);

      const stripped = firstEntries.filter((entry: unknown) => {
        if (typeof entry !== "object" || entry === null) return true;
        return (entry as Record<string, unknown>).customType !== REPLAY_NOTICE_ENTRY;
      });
      const file = await writeJournal("disk-no-notice", stripped as readonly JournalRow[]);
      const diskEntries = await readJournalEntries(file);
      expect(noticeData(diskEntries)).toHaveLength(0);

      const second = await bootConsumer("disk-gap-neg-b", {
        entries: diskEntries,
      });
      await second.tick();

      expect(gapDeliveries(second.fixture.deliveries)).toHaveLength(0);
      expect(noticeData(firstEntries).length).toBeGreaterThan(0);

      await second.stop();
    })
  );
});

describe("gap notice with consumer_start and saved resume", () => {
  test(
    "a consumer with a saved resume receives gap_floor from consumer_start and persists it through disk reboots",
    inRow(async () => {
      const binding: Binding = { sessionId: SESSION, journalId: SESSION };
      const now = Date.now();

      const priorPosition = hostRecord(
        binding,
        "relay-position",
        {
          consumer: STREAM,
          sequence: 50,
          follows: { "topic-resume": now - 120_000 },
        },
        now - 60_000
      );
      const priorEntries = [
        {
          type: "custom" as const,
          customType: HOST_RECORD_ENTRY,
          data: { records: [priorPosition] },
        },
      ];

      const first = await bootConsumer("floor-gap-a", {
        gap: true,
        entries: priorEntries,
        consumerStart: 10,
      });

      expect(first.registrations.length).toBeGreaterThan(0);
      const reg = first.registrations[0]!;
      expect(reg.delivery?.resume).toEqual({ stream_id: STREAM, seq: 50 });

      const displayed = gapDeliveries(first.fixture.deliveries);
      expect(displayed).toHaveLength(1);
      const delivery = first.fixture.deliveries.find(
        (d) =>
          d.customType === "envoy-message" && d.content.includes("no longer holds some messages")
      )!;
      expect(delivery.display).toBe(true);
      expect(delivery.options).toEqual(expect.objectContaining({ triggerTurn: false }));

      const displayedId = detailNoticeId(delivery.details);
      if (displayedId === undefined || displayedId.length === 0) {
        throw new Error("the displayed gap notice must carry its event id");
      }
      expect(delivery.details).toEqual(
        expect.objectContaining({
          localNotice: true,
          envoyIdentity: expect.objectContaining({ eventId: displayedId }),
        })
      );

      const firstEntries = first.entries();
      const file = await writeJournal("floor-disk-a", firstEntries as readonly JournalRow[]);
      const diskEntries = await readJournalEntries(file);

      const diskPosition = projectPosition(binding, diskEntries);
      if (diskPosition === undefined) {
        throw new Error("disk projection must produce a position after a gap response");
      }
      expect(diskPosition.gap_floor).toBe(9);
      expect(noticeData(diskEntries).map(({ id }) => id)).toEqual([displayedId]);
      expect(diskPosition.resume).toEqual({ stream_id: STREAM, seq: 9 });

      await first.tick();
      expect(gapDeliveries(first.fixture.deliveries)).toHaveLength(1);

      const inbox = first.relay(100, peer("after-floor-gap"));
      await until(
        "post-floor delivery",
        rowProbe(() => first.replies(inbox).includes("done"))
      );
      expect(first.cards("after-floor-gap")).toHaveLength(1);

      await first.stop();

      const afterEntries = first.entries();
      const secondFile = await writeJournal("floor-disk-b", afterEntries as readonly JournalRow[]);
      const secondDiskEntries = await readJournalEntries(secondFile);

      const writtenIds = writtenNoticeIds(secondDiskEntries);
      expect(writtenIds).toEqual([displayedId]);

      const secondPosition = projectPosition(binding, secondDiskEntries);
      if (secondPosition === undefined) {
        throw new Error("second disk projection must produce a position");
      }
      expect(secondPosition.gap_floor).toBeUndefined();
      expect(secondPosition.resume).toEqual({ stream_id: STREAM, seq: 100 });

      const second = await bootConsumer("floor-gap-b", {
        entries: secondDiskEntries,
      });

      expect(second.registrations.length).toBeGreaterThan(0);
      expect(second.registrations[0]!.delivery?.resume).toEqual({ stream_id: STREAM, seq: 100 });

      await second.tick();

      expect(gapDeliveries(second.fixture.deliveries)).toHaveLength(0);

      await second.tick();
      expect(gapDeliveries(second.fixture.deliveries)).toHaveLength(0);

      await second.stop();
    })
  );
});
