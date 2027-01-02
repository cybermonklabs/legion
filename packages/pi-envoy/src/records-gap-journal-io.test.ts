import { afterAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Binding, HostRecord } from "@legion/envoy-client/host/records";
import { hostRecord, projectRecords } from "@legion/envoy-client/host/records";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { HOST_RECORD_ENTRY, hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { useExtensionHarness } from "../test/extension-harness";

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

function journalEntry(record: HostRecord, parentId: string | null = null): JournalRow {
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

  const file = await writeJournal("gap-round-trip", [journalEntry(record)]);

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

  const file = await writeJournal("plain-round-trip", [journalEntry(record)]);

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

  const row1 = journalEntry(gapRecord);
  const row2 = journalEntry(laterRecord, row1.id);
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
