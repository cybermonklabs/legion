import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import type { ProxyConfig } from "./config.ts";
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
  session?: string;
  destination?: string;
}

export function dailyReportStream(config: Pick<ProxyConfig, "path" | "owner">) {
  return JSON.stringify([config.path, config.owner.email.toLowerCase()]);
}

export function runReportPath(): string {
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(state, "legion", "owner-proxy", "reports.jsonl");
}

async function withRunReport<T>(
  readable: boolean,
  use: (file: FileHandle) => Promise<T>,
  path = runReportPath(),
  lockWaitSeconds = 5
) {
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
    const lock = Bun.spawn(["flock", "--exclusive", "--wait", String(lockWaitSeconds), "0"], {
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

async function readReportText(file: FileHandle): Promise<string> {
  const contents = await file.readFile();
  const end = contents.lastIndexOf(10) + 1;
  if (end === contents.length) return contents.toString("utf8");
  try {
    JSON.parse(contents.subarray(end).toString("utf8"));
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    await file.truncate(end);
    await file.writeFile(
      `${JSON.stringify({
        type: "report_tail_recovered",
        at: new Date().toISOString(),
        discarded_bytes: contents.length - end,
      })}\n`
    );
    await file.sync();
    return contents.subarray(0, end).toString("utf8");
  }
  await file.writeFile("\n");
  await file.sync();
  return contents.toString("utf8");
}

async function readReportRows(file: FileHandle) {
  return (await readReportText(file))
    .split("\n")
    .filter(Boolean)
    .map((line) => asObject(JSON.parse(line)));
}

async function readDailyReports(file: FileHandle, stream: string) {
  const reports: DailyRunReport[] = [];
  for (const row of await readReportRows(file)) {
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
      session: typeof row.session === "string" ? row.session : undefined,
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

export function saveDailyRunReview(
  identity: { stream: string; day: string; owner: string },
  entryIds: ReadonlySet<string>,
  render: () => string | undefined
): Promise<string | undefined> {
  return withRunReport(true, async (file) => {
    const reviews = (await readReportRows(file)).filter(
      (row) => row?.type === "daily_review" && row.day === identity.day
    );
    const previous = reviews.find((row) => row?.stream === identity.stream);
    if (previous) {
      if (typeof previous.body !== "string")
        throw new Error(`Invalid daily review in ${runReportPath()}`);
      return previous.body;
    }
    const legacyBodies = reviews.flatMap((row) => {
      if (
        row?.stream !== undefined ||
        row?.owner !== identity.owner ||
        typeof row.body !== "string"
      )
        return [];
      const sections = [...row.body.matchAll(/^## Review ([0-7][0-9A-HJKMNP-TV-Z]{25})$/gm)];
      return sections.length && sections.every(([, id]) => entryIds.has(id ?? ""))
        ? [row.body]
        : [];
    });
    if (legacyBodies.length === 1) return legacyBodies[0];
    const body = render();
    if (body === undefined) return;
    await file.writeFile(`${JSON.stringify({ type: "daily_review", ...identity, body })}\n`);
    await file.sync();
    return body;
  });
}

export function withDailyReportDelivery<T>(deliver: () => Promise<T>): Promise<T> {
  return withRunReport(false, deliver, `${runReportPath()}.delivery.lock`);
}

export function withDailyAskDelivery<T>(
  identity: string,
  deliver: (
    senders: ReadonlySet<string>,
    recordAttempt: (sender: string) => Promise<void>
  ) => Promise<T>
): Promise<T> {
  return withRunReport(
    true,
    async (file) => {
      const senders = new Set<string>();
      for (const row of await readReportRows(file)) {
        if (row?.type !== "daily_ask_attempt" || row.identity !== identity || row.sender === null)
          continue;
        if (typeof row.sender !== "string" || !row.sender) {
          throw new Error("Invalid daily review ask attempt");
        }
        senders.add(row.sender);
      }
      return deliver(senders, async (sender) => {
        if (senders.has(sender)) return;
        await file.writeFile(
          `${JSON.stringify({ type: "daily_ask_attempt", identity, sender })}\n`
        );
        await file.sync();
        senders.add(sender);
      });
    },
    `${runReportPath()}.ask-delivery.jsonl`,
    95
  );
}

export async function appendRunReport(record: Record<string, unknown>): Promise<void> {
  await withRunReport(true, async (file) => {
    const { size } = await file.stat();
    if (size > 0) {
      const last = Buffer.alloc(1);
      await file.read(last, 0, 1, size - 1);
      if (last[0] !== 10) await readReportText(file);
    }
    await file.writeFile(`${JSON.stringify(record)}\n`);
  });
}
