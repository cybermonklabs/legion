import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open, realpath } from "node:fs/promises";
import { dirname, join } from "node:path";
import { runReportPath } from "./run-report-file.ts";
import { askRefFits } from "./sample-dispatch.ts";
import {
  readSampleJournal,
  type SampleJournalRecord,
  type SampleOpenOutcome,
  type SampleWakePorts,
} from "./sample-draw.ts";

type AdmittedOutcome = Exclude<SampleOpenOutcome, { status: "refused" }>;

interface NativeOutcome {
  type: "native_outcome";
  key: string;
  authScope: string;
  issue: string;
  outcome: AdmittedOutcome;
}

export type SampleJournalStore = SampleWakePorts["journal"] & {
  nativeOutcome(key: string, authScope: string): Promise<AdmittedOutcome | undefined>;
  saveOutcome(
    key: string,
    authScope: string,
    issue: string,
    outcome: AdmittedOutcome
  ): Promise<void>;
  receiptedAsks(): Promise<readonly string[]>;
};

async function journalPath(configPath: string) {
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
  if (bytes.length === 0) return [];
  if (bytes.at(-1) !== 10) throw new Error("Incomplete sample journal record");
  return bytes
    .toString("utf8")
    .slice(0, -1)
    .split("\n")
    .map((line) => JSON.parse(line));
}

async function readSavedRows(configPath: string) {
  const path = await journalPath(configPath);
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

function receivedAskRefs(rows: readonly (SampleJournalRecord | NativeOutcome)[]) {
  return rows.flatMap((row) => {
    if (row.type !== "native_outcome" || row.outcome?.status === "landed") return [];
    const ref = `dispatch://${row.issue}/ask/${row.outcome?.status === "opened" ? row.outcome.id : ""}`;
    if (!/^[A-Z][A-Z0-9]*-\d+$/.test(row.issue) || !askRefFits(ref, row.issue)) {
      throw new Error("Sample journal contains an invalid native ask receipt");
    }
    return [ref];
  });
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
  const path = await journalPath(configPath);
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
    const append = async (record: SampleJournalRecord | NativeOutcome) => {
      await file.writeFile(`${JSON.stringify(record)}\n`);
      await file.sync();
    };
    return await use({
      read: async () =>
        (await readRecords(file)).filter((record) => record.type !== "native_outcome"),
      append,
      async nativeOutcome(key, authScope) {
        const previous = (await readRecords(file)).findLast(
          (row): row is NativeOutcome => row.type === "native_outcome" && row.key === key
        );
        if (previous && previous.authScope !== authScope)
          throw new Error("Sample receipt belongs to a different Dispatch auth scope");
        return previous?.outcome;
      },
      saveOutcome: (key, authScope, issue, outcome) =>
        append({ type: "native_outcome", key, authScope, issue, outcome }),
      receiptedAsks: async () => receivedAskRefs(await readRecords(file)),
    });
  } finally {
    await file.close();
  }
}
