import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open, realpath } from "node:fs/promises";
import { dirname, join } from "node:path";
import { runReportPath } from "./run-report-file.ts";
import { askRefFits } from "./sample-dispatch.ts";
import {
  readSampleJournal,
  type SampleJournal,
  type SampleJournalRecord,
  type SampleOpenOutcome,
  type SampleRequest,
  type SampleWakePorts,
} from "./sample-draw.ts";
import { attemptKey } from "./sample-journal.ts";
import { drawKey } from "./sample-population.ts";

type AdmittedOutcome = Exclude<SampleOpenOutcome, { status: "refused" }>;

interface NativeOutcome {
  type: "native_outcome";
  key: string;
  authScope: string;
  issue: string;
  outcome: AdmittedOutcome | { status: "landed" };
}

export type SampleJournalStore = SampleWakePorts["journal"] & {
  appendAll(records: readonly SampleJournalRecord[]): Promise<void>;
  recoverUnknownRequests(options?: { includeInterrupted?: boolean }): Promise<{
    draws: Set<string>;
    pendingReports: { request: SampleRequest; unconfirmed: boolean }[];
  }>;
  nativeOutcome(
    key: string,
    authScope: string,
    issue: string
  ): Promise<AdmittedOutcome | undefined>;
  saveOutcome(
    key: string,
    authScope: string,
    issue: string,
    outcome: AdmittedOutcome
  ): Promise<void>;
  receiptedAsks(): Promise<readonly string[]>;
};

export async function sampleJournalPath(configPath: string): Promise<string> {
  const scope = createHash("sha256")
    .update(await realpath(configPath))
    .digest("hex");
  return join(dirname(runReportPath()), `samples-${scope}.jsonl`);
}

async function openJournal(path: string, writing: boolean) {
  const directory = dirname(path);
  if (writing) await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o022)
    throw new Error("Unsafe sample journal directory");
  const file = await open(
    path,
    (writing ? constants.O_RDWR | constants.O_APPEND | constants.O_CREAT : constants.O_RDONLY) |
      constants.O_NOFOLLOW |
      constants.O_NONBLOCK,
    0o600
  );
  try {
    const stat = await file.stat();
    if (
      !stat.isFile() ||
      stat.uid !== parent.uid ||
      stat.nlink !== 1 ||
      (stat.mode & 0o777) !== 0o600
    )
      throw new Error("Unsafe sample journal file");
    return file;
  } catch (error) {
    await file.close();
    throw error;
  }
}

async function readRecords(file: FileHandle): Promise<(SampleJournalRecord | NativeOutcome)[]> {
  const bytes = Buffer.alloc((await file.stat()).size);
  for (let offset = 0; offset < bytes.length; ) {
    const { bytesRead } = await file.read(bytes, offset, bytes.length - offset, offset);
    if (!bytesRead) throw new Error("Sample journal changed during read");
    offset += bytesRead;
  }
  return parseJournalLines(bytes.toString("utf8"));
}

function parseJournalLines(text: string): (SampleJournalRecord | NativeOutcome)[] {
  if (!text) return [];
  if (!text.endsWith("\n")) throw new Error("Incomplete sample journal record");
  return text
    .slice(0, -1)
    .split("\n")
    .map((line) => JSON.parse(line));
}

async function readSavedRows(configPath: string) {
  const path = await sampleJournalPath(configPath);
  const file = await openJournal(path, false).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
  });
  if (!file) return [];
  try {
    return await readRecords(file);
  } finally {
    await file.close();
  }
}

function nativeOutcome(saved: NativeOutcome["outcome"] | undefined): AdmittedOutcome | undefined {
  return saved?.status === "landed" ? { status: "unknown" } : saved;
}

function receivedAskRefs(rows: readonly (SampleJournalRecord | NativeOutcome)[]) {
  return rows.flatMap((row) => {
    if (row.type !== "native_outcome") return [];
    if (
      typeof row.key !== "string" ||
      !row.key.trim() ||
      typeof row.authScope !== "string" ||
      !row.authScope.trim() ||
      typeof row.issue !== "string" ||
      !/^[A-Z][A-Z0-9]*-\d+$/.test(row.issue)
    )
      throw new Error("Sample journal contains an invalid native ask receipt");
    const outcome = nativeOutcome(row.outcome);
    if (outcome?.status === "unknown") return [];
    const ref = `dispatch://${row.issue}/ask/${outcome?.status === "opened" ? outcome.id : ""}`;
    if (!askRefFits(ref, row.issue)) {
      throw new Error("Sample journal contains an invalid native ask receipt");
    }
    return [ref];
  });
}

function* missingUnknownRequests(
  rows: readonly (SampleJournalRecord | NativeOutcome)[],
  state: SampleJournal,
  includeInterrupted = false
) {
  const native = new Map(
    rows.flatMap((row) => (row.type === "native_outcome" ? [[row.key, row] as const] : []))
  );
  const opened = new Set(state.opened.map(({ wakeId, sample }) => drawKey(wakeId, sample.item)));
  for (const [draw, attempts] of state.openings) {
    if (opened.has(draw) || state.unknown.has(draw)) continue;
    const request = attempts.findLast(
      ({ attempt }) => !state.refusals.has(attemptKey(draw, attempt))
    );
    if (!request) continue;
    const outcome = native.get(request.key);
    if (
      outcome &&
      (outcome.authScope !== request.authScope || outcome.issue !== request.request.issue)
    )
      throw new Error("Sample outcome does not match its request");
    const saved = nativeOutcome(outcome?.outcome);
    if (saved?.status === "opened" || (!saved && !includeInterrupted)) continue;
    const { key, wakeId, identity, attempt } = request;
    const unconfirmed = saved === undefined;
    const record: SampleJournalRecord = {
      type: "unknown",
      key,
      wakeId,
      identity,
      attempt,
      ...(unconfirmed && { unconfirmed: true }),
    };
    yield { draw, record, request, unconfirmed };
  }
}

export async function readSampleJournalInput(path: string): Promise<SampleJournalRecord[]> {
  const text = await Bun.file(path).text();
  if (!text && !path.endsWith(".jsonl")) throw new Error("Empty sample journal export");
  const rows: (SampleJournalRecord | NativeOutcome)[] = text.trimStart().startsWith("[")
    ? JSON.parse(text)
    : parseJournalLines(text);
  if (!Array.isArray(rows)) throw new Error("A sample journal needs an array of records");
  receivedAskRefs(rows);
  const records = rows.filter((row) => row.type !== "native_outcome");
  const state = readSampleJournal(records);
  for (const { record } of missingUnknownRequests(rows, state)) records.push(record);
  return records;
}

export async function readSampleSnapshot(configPath: string): Promise<{
  records: SampleJournalRecord[];
  receiptedAsks: string[];
}> {
  const rows = await readSavedRows(configPath);
  const records = rows.filter((row) => row.type !== "native_outcome");
  readSampleJournal(records);
  return { records, receiptedAsks: receivedAskRefs(rows) };
}

export async function readSampleRecords(configPath: string): Promise<SampleJournalRecord[]> {
  return (await readSavedRows(configPath)).filter((row) => row.type !== "native_outcome");
}

export async function withSampleJournal<T>(
  configPath: string,
  use: (journal: SampleJournalStore) => Promise<T>
): Promise<T> {
  return withSampleJournalFile(await sampleJournalPath(configPath), use);
}

export async function withSampleJournalFile<T>(
  path: string,
  use: (journal: SampleJournalStore) => Promise<T>
): Promise<T> {
  const file = await openJournal(path, true);
  try {
    // The child locks the same open file description. Closing it here releases the lock.
    const lock = Bun.spawn(["flock", "--exclusive", "--wait", "30", "0"], {
      stdin: file.fd,
      stdout: "ignore",
      stderr: "ignore",
    });
    if ((await lock.exited) !== 0) throw new Error("Cannot lock the sample journal");
    const directory = await open(dirname(path), constants.O_RDONLY | constants.O_DIRECTORY);
    try {
      await directory.sync();
    } finally {
      await directory.close();
    }
    const appendAll = async (records: readonly (SampleJournalRecord | NativeOutcome)[]) => {
      await file.writeFile(records.map((record) => `${JSON.stringify(record)}\n`).join(""));
      await file.sync();
    };
    return await use({
      read: async () =>
        (await readRecords(file)).filter((record) => record.type !== "native_outcome"),
      append: (record) => appendAll([record]),
      appendAll,
      async recoverUnknownRequests({ includeInterrupted = false } = {}) {
        const rows = await readRecords(file);
        const state = readSampleJournal(rows.filter((row) => row.type !== "native_outcome"));
        const draws = new Set(state.unknown.keys());
        const pendingReports = [];
        const repaired: SampleJournalRecord[] = [];
        for (const [draw, { request, unconfirmed }] of state.unknown) {
          if (!state.reportedUnknown.has(draw)) pendingReports.push({ request, unconfirmed });
        }
        for (const { draw, record, request, unconfirmed } of missingUnknownRequests(
          rows,
          state,
          includeInterrupted
        )) {
          repaired.push(record);
          draws.add(draw);
          pendingReports.push({ request, unconfirmed });
        }
        if (repaired.length) await appendAll(repaired);
        return { draws, pendingReports };
      },
      async nativeOutcome(key, authScope, issue) {
        const previous = (await readRecords(file)).findLast(
          (row): row is NativeOutcome => row.type === "native_outcome" && row.key === key
        );
        if (previous && (previous.authScope !== authScope || previous.issue !== issue))
          throw new Error("Sample receipt does not match its request scope and issue");
        return nativeOutcome(previous?.outcome);
      },
      saveOutcome: (key, authScope, issue, outcome) =>
        appendAll([{ type: "native_outcome", key, authScope, issue, outcome }]),
      receiptedAsks: async () => receivedAskRefs(await readRecords(file)),
    });
  } finally {
    await file.close();
  }
}
