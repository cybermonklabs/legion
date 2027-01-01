import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { acquireExclusiveFlock, tryAcquireExclusiveFlock } from "./file-flock.ts";
import { asObject } from "./json.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

export function runReportPath(): string {
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(state, "legion", "owner-proxy", "reports.jsonl");
}

export async function withRunReport<T>(
  readable: boolean,
  use: (file: FileHandle) => Promise<T>,
  path = runReportPath(),
  lockWaitSeconds = 5
): Promise<T> {
  checkWakeDeadline();
  const directory = dirname(path);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o022) {
    throw new Error(`Unsafe owner proxy report directory: ${directory}`);
  }
  const file = await open(
    path,
    (readable ? constants.O_RDWR : constants.O_WRONLY) |
      constants.O_APPEND |
      constants.O_CREAT |
      constants.O_NOFOLLOW |
      constants.O_NONBLOCK,
    0o600
  );
  try {
    const stat = await file.stat();
    if (!stat.isFile() || stat.uid !== parent.uid || stat.nlink !== 1) {
      throw new Error(`Unsafe owner proxy report file: ${path}`);
    }
    if ((stat.mode & 0o777) !== 0o600) await file.chmod(0o600);
    const acquired =
      lockWaitSeconds === 0
        ? tryAcquireExclusiveFlock(file.fd)
        : await acquireExclusiveFlock(file.fd, lockWaitSeconds * 1_000);
    if (!acquired) throw new Error(`Cannot lock owner proxy report file: ${path}`);
    return await use(file);
  } finally {
    await file.close();
  }
}

function* reportLines(contents: Buffer) {
  for (let start = 0, line = 1; start < contents.length; line++) {
    const newline = contents.indexOf(10, start);
    const end = newline < 0 ? contents.length : newline;
    yield { line, bytes: contents.subarray(start, end) };
    start = end + 1;
  }
}

const utf8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

function parseReportRow(bytes: Buffer): Record<string, unknown> | null {
  try {
    return asObject(JSON.parse(utf8.decode(bytes)));
  } catch {
    return null;
  }
}

function parseRunReportRow(bytes: Buffer): Record<string, unknown> | null {
  const row = parseReportRow(bytes);
  if (
    row?.type !== "report" ||
    (row.delivery_scope === undefined &&
      row.delivery_key === undefined &&
      row.delivery_body === undefined)
  )
    return row;
  const failure = asObject(row.failure);
  return typeof row.delivery_scope === "string" &&
    row.delivery_scope &&
    typeof row.delivery_key === "string" &&
    row.delivery_key &&
    typeof row.delivery_body === "string" &&
    typeof failure?.type === "string" &&
    failure.type &&
    typeof failure.message === "string" &&
    typeof failure.at === "string" &&
    Number.isFinite(Date.parse(failure.at))
    ? row
    : null;
}

function finalSeparator(contents: Buffer): string {
  return contents.length && contents[contents.length - 1] !== 10 ? "\n" : "";
}

export async function readReportRows(file: FileHandle, journal = "report checkpoint") {
  const contents = await file.readFile();
  const rows = [];
  for (const { line, bytes } of reportLines(contents)) {
    const row = parseReportRow(bytes);
    if (!row) throw new Error(`Unreadable owner proxy ${journal} at line ${line}`);
    rows.push(row);
  }
  if (finalSeparator(contents)) {
    await file.writeFile("\n");
    await file.sync();
  }
  return rows;
}

export async function readRunReportRows(file: FileHandle): Promise<Record<string, unknown>[]> {
  const contents = await file.readFile();
  const rows: Record<string, unknown>[] = [];
  const damaged = [];
  const diagnosed = new Set<string>();
  for (const { line, bytes } of reportLines(contents)) {
    const row = parseRunReportRow(bytes);
    if (row) {
      rows.push(row);
      if (row.type === "report_row_unreadable") diagnosed.add(`${row.line}:${row.row_hash}`);
    } else {
      const row_hash = createHash("sha256").update(bytes).digest("hex");
      damaged.push({ type: "report_row_unreadable", line, row_hash, at: new Date().toISOString() });
    }
  }
  const newDiagnostics = damaged.filter(
    ({ line, row_hash }) => !diagnosed.has(`${line}:${row_hash}`)
  );
  const appended =
    finalSeparator(contents) + newDiagnostics.map((row) => `${JSON.stringify(row)}\n`).join("");
  if (appended) {
    await file.writeFile(appended);
    await file.sync();
  }
  return [...rows, ...newDiagnostics];
}

export async function appendRunReport(
  record: Record<string, unknown>,
  { durable = false, lockWaitSeconds }: { durable?: boolean; lockWaitSeconds?: number } = {}
): Promise<void> {
  const append = async (file: FileHandle) => {
    const { type, delivery_scope: scope, delivery_key: key } = record;
    if (type === "report" && typeof scope === "string" && typeof key === "string") {
      const rows = await readRunReportRows(file);
      if (
        rows.some(
          (row) => row?.type === type && row.delivery_scope === scope && row.delivery_key === key
        )
      )
        return;
    } else {
      const { size } = await file.stat();
      if (size > 0) {
        const last = Buffer.alloc(1);
        await file.read(last, 0, 1, size - 1);
        if (last[0] !== 10) await readRunReportRows(file);
      }
    }
    await file.writeFile(`${JSON.stringify(record)}\n`);
    if (durable) await file.sync();
  };
  await withRunReport(true, append, undefined, lockWaitSeconds);
}

function runFailureType(record: Record<string, unknown>): unknown {
  if (
    record.type === "report" &&
    record.kind === "proxy" &&
    record.state === "committed_unattributed" &&
    record.failure_type === "dispatch_committed_unattributed"
  ) {
    return record.failure_type;
  }
  return record.type;
}

export function appendRunReportOnce(
  record: { type: string; failure_key: string } & Record<string, unknown>,
  lockWaitSeconds?: number
): Promise<void> {
  const append = async (file: FileHandle) => {
    const type = runFailureType(record);
    const rows = await readRunReportRows(file);
    if (
      rows.some((row) => runFailureType(row) === type && row.failure_key === record.failure_key)
    ) {
      return;
    }
    await file.writeFile(`${JSON.stringify(record)}\n`);
    await file.sync();
  };
  return withRunReport(true, append, undefined, lockWaitSeconds);
}
