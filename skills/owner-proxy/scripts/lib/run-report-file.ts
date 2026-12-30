import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { asObject } from "./json.ts";

export interface DailyRunReport {
  type: "daily_report";
  stream: string;
  day: string;
  at: string;
  acts: number;
  act_keys: string[];
  correction_entry_ids: string[];
  body: string;
  owner: string;
  destination?: string;
}

export function runReportPath(): string {
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(state, "legion", "owner-proxy", "reports.jsonl");
}

async function withRunReport<T>(readable: boolean, use: (file: FileHandle) => Promise<T>) {
  const path = runReportPath();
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
    const lock = Bun.spawn(["flock", "--exclusive", "--wait", "5", "0"], {
      env: process.env,
      stdin: file.fd,
      stdout: "ignore",
      stderr: "ignore",
    });
    if ((await lock.exited) !== 0) throw new Error(`Cannot lock owner proxy report file: ${path}`);
    return await use(file);
  } finally {
    await file.close();
  }
}

async function readDailyReports(file: FileHandle, stream: string) {
  const reports: DailyRunReport[] = [];
  for (const line of (await file.readFile("utf8")).split("\n")) {
    if (!line) continue;
    const row = asObject(JSON.parse(line));
    if (row?.type !== "daily_report" || row.stream !== stream) continue;
    const correctionEntryIds = row.correction_entry_ids ?? [];
    if (
      typeof row.day !== "string" ||
      typeof row.at !== "string" ||
      typeof row.body !== "string" ||
      typeof row.owner !== "string" ||
      !Array.isArray(row.act_keys) ||
      !row.act_keys.every((key) => typeof key === "string") ||
      row.acts !== row.act_keys.length ||
      !Array.isArray(correctionEntryIds) ||
      !correctionEntryIds.every((id) => typeof id === "string")
    )
      throw new Error(`Invalid daily report in ${runReportPath()}`);
    reports.push({
      type: "daily_report",
      stream,
      day: row.day,
      at: row.at,
      body: row.body,
      owner: row.owner,
      acts: row.acts,
      act_keys: row.act_keys,
      correction_entry_ids: correctionEntryIds,
      destination: typeof row.destination === "string" ? row.destination : undefined,
    });
  }
  return reports;
}

export function readDailyRunReports(stream: string): Promise<DailyRunReport[]> {
  return withRunReport(true, (file) => readDailyReports(file, stream));
}

export function saveDailyRunReport(report: DailyRunReport): Promise<DailyRunReport> {
  return withRunReport(true, async (file) => {
    const previous = (await readDailyReports(file, report.stream)).find(
      (row) => row.day === report.day
    );
    if (previous) return previous;
    await file.writeFile(`${JSON.stringify(report)}\n`);
    await file.sync();
    return report;
  });
}

export async function appendRunReport(record: Record<string, unknown>): Promise<void> {
  await withRunReport(false, (file) => file.writeFile(`${JSON.stringify(record)}\n`));
}

export async function appendActRunReport(
  key: string,
  record: Record<string, unknown>
): Promise<void> {
  await withRunReport(true, async (file) => {
    const logged = (await file.readFile("utf8")).split("\n").some((line) => {
      if (!line) return false;
      const value = asObject(JSON.parse(line));
      return value?.key === key;
    });
    if (logged) return;
    await file.writeFile(`${JSON.stringify({ ...record, key })}\n`);
    await file.sync();
  });
}
