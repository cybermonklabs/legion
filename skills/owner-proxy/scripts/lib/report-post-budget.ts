import { constants } from "node:fs";
import { lstat, mkdir, open, rename, unlink } from "node:fs/promises";
import { dirname, join } from "node:path";
import { appendRunReport, runReportPath } from "./run-report-file.ts";
import { checkWakeDeadline, wakeDeadlineSignal } from "./wake-deadline.ts";

const intervalMs = 5 * 60_000;
const individualLimit = 3;
const safeOpen = constants.O_NOFOLLOW | constants.O_NONBLOCK;
const wakePosts = new WeakMap<AbortSignal, number>();

interface SummaryTarget {
  issue: string;
  origin: string;
}

interface ReportWindow {
  window: number;
  posted: number;
  omitted: number;
  target?: SummaryTarget;
}

interface OmittedSummary {
  target?: SummaryTarget;
  count: number;
  window: number;
}

async function openPrivate(path: string, flags: number, uid: number) {
  const file = await open(path, flags | safeOpen, 0o600);
  try {
    const stat = await file.stat();
    if (!stat.isFile() || stat.uid !== uid || stat.nlink !== 1 || (stat.mode & 0o777) !== 0o600) {
      throw new Error(`Unsafe owner proxy post budget file: ${path}`);
    }
    return file;
  } catch (error) {
    await file.close();
    throw error;
  }
}

async function readCounter(path: string, uid: number): Promise<ReportWindow | undefined> {
  const file = await openPrivate(path, constants.O_RDONLY, uid).catch(
    (error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw error;
      return undefined;
    }
  );
  if (!file) return undefined;
  try {
    const row: Partial<ReportWindow> | null = JSON.parse(await file.readFile("utf8"));
    const counts = [row?.window, row?.posted, row?.omitted];
    if (
      counts.every(
        (value) => typeof value === "number" && Number.isSafeInteger(value) && value >= 0
      ) &&
      (row?.posted ?? Infinity) <= individualLimit &&
      (row?.target === undefined ||
        (typeof row.target?.issue === "string" &&
          /^[A-Z][A-Z0-9]*-\d+$/.test(row.target.issue) &&
          typeof row.target.origin === "string"))
    ) {
      return row as ReportWindow;
    }
    throw new Error(`Invalid owner proxy post budget: ${path}`);
  } finally {
    await file.close();
  }
}

async function saveCounter(path: string, value: ReportWindow, uid: number) {
  const temp = `${path}.pending`;
  await unlink(temp).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
  });
  const file = await openPrivate(
    temp,
    constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL,
    uid
  );
  try {
    await file.writeFile(`${JSON.stringify(value)}\n`);
    await file.sync();
  } finally {
    await file.close();
  }
  await rename(temp, path);
  const directory = await open(
    dirname(path),
    constants.O_RDONLY | constants.O_DIRECTORY | safeOpen
  );
  try {
    await directory.sync();
  } finally {
    await directory.close();
  }
}

export async function claimReportPost(
  report: { destination: string; body?: string },
  target?: SummaryTarget,
  includeInSummary = true
): Promise<{ sent: boolean; settled?: OmittedSummary }> {
  checkWakeDeadline();
  const wake = wakeDeadlineSignal();
  const directory = dirname(runReportPath());
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o022) {
    throw new Error(`Unsafe owner proxy report directory: ${directory}`);
  }
  const path = join(directory, "report-posts.json");
  const lock = await openPrivate(`${path}.lock`, constants.O_RDWR | constants.O_CREAT, parent.uid);
  try {
    checkWakeDeadline();
    const acquire = Bun.spawn(["flock", "--exclusive", "--wait", "5", "0"], {
      stdin: lock.fd,
      stdout: "ignore",
      stderr: "ignore",
      signal: wake,
    });
    const status = await acquire.exited;
    checkWakeDeadline();
    if (status !== 0) throw new Error(`Cannot lock owner proxy post budget: ${path}`);
    const previous = await readCounter(path, parent.uid);
    const now = new Date(Date.now());
    const window = Math.max(previous?.window ?? 0, Math.floor(now.getTime() / intervalMs));
    const count = previous?.window === window ? previous : { window, posted: 0, omitted: 0 };
    const postedByWake = wake ? (wakePosts.get(wake) ?? 0) : 0;
    const windowFull = count.posted >= individualLimit;
    if (!windowFull && postedByWake < individualLimit) {
      let settled: OmittedSummary | undefined;
      if (previous && previous.window < window && previous.omitted > 0) {
        settled = { window: previous.window, count: previous.omitted, target: previous.target };
        await appendRunReport({ type: "report_posts_omitted", at: now.toISOString(), ...settled });
      }
      await saveCounter(path, { ...count, posted: count.posted + 1 }, parent.uid);
      if (wake) wakePosts.set(wake, postedByWake + 1);
      return { sent: true, settled };
    }
    await appendRunReport({
      ...report,
      type: "report_post_refused",
      at: now.toISOString(),
      window,
    });
    if (!includeInSummary || !windowFull) return { sent: false };
    await saveCounter(
      path,
      { ...count, omitted: count.omitted + 1, target: count.target ?? target },
      parent.uid
    );
    return { sent: false };
  } finally {
    await lock.close();
  }
}
