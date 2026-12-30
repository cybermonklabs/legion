import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { dailyReportStream, readDailyRunReports } from "./run-report-file.ts";

const DAY_MS = 24 * 60 * 60_000;

export interface DailyWindow {
  day: string;
  from: Date;
  to: Date;
}

function windowForDay(day: string, reviewAt: string): DailyWindow {
  const to = new Date(`${day}T${reviewAt.slice(0, 5)}:00Z`);
  return { day, from: new Date(to.getTime() - DAY_MS), to };
}

export function dailyWindow(now: Date, reviewAt: string): DailyWindow | undefined {
  const window = windowForDay(now.toISOString().slice(0, 10), reviewAt);
  if (now < window.to) return;
  return window;
}

export function completedDailyReports(records: readonly ProxyEntry[]) {
  const completed = new Map<string, ProxyEntry>();
  for (const entry of records) {
    if (
      entry.type === "daily_report" &&
      typeof entry.day === "string" &&
      (entry.state === "sent" || entry.state === "local")
    ) {
      completed.set(entry.day, entry);
    }
  }
  return completed;
}

export function scheduledDailyWork({
  config,
  records,
  now,
  retryEarlier = false,
}: {
  config: Pick<ProxyConfig, "review_at">;
  records: readonly ProxyEntry[];
  now: Date;
  retryEarlier?: boolean;
}): WorkItem[] {
  const settled = new Set(
    records.filter((row) => row.type === "review_comment_done").map((row) => row.comment_entry_id)
  );
  const work: WorkItem[] = [];
  for (const row of records) {
    if (row.type !== "review_comment" || settled.has(row.id)) continue;
    work.push({
      kind: "proxy",
      reason: "review",
      item: row.item ?? "dispatch://owner-proxy/review-comment",
      entry_id: row.id,
      revision: null,
      project: row.project ?? "",
      mode: row.mode ?? "shadow",
      arrived: row.at,
      free_at: row.at,
    });
  }
  const window =
    dailyWindow(now, config.review_at) ??
    (retryEarlier
      ? windowForDay(new Date(now.getTime() - DAY_MS).toISOString().slice(0, 10), config.review_at)
      : undefined);
  if (
    !window ||
    (!retryEarlier &&
      records.some(
        (entry) =>
          entry.type === "daily_report" &&
          entry.day === window.day &&
          (entry.state === "sent" || entry.state === "local")
      ))
  ) {
    return work;
  }
  const at = window.to.toISOString();
  return [
    ...work,
    {
      kind: "proxy",
      reason: "review",
      item: "dispatch://owner-proxy/daily-review",
      entry_id: window.day,
      revision: window.day,
      project: "",
      mode: "shadow",
      arrived: at,
      free_at: at,
    },
  ];
}

export async function scheduledDailyWakeWork(input: {
  config: ProxyConfig;
  records: readonly ProxyEntry[];
  now: Date;
}) {
  const { config, records, now } = input;
  const day = now.toISOString().slice(0, 10);
  const window = dailyWindow(now, config.review_at);
  const completed = completedDailyReports(records);
  if (window && !completed.has(day)) return scheduledDailyWork(input);
  let retryEarlier: boolean;
  try {
    const saved = await readDailyRunReports(dailyReportStream(config));
    retryEarlier = saved.some((report) => report.day < day && !completed.has(report.day));
  } catch (error) {
    console.error(`Could not read saved daily reports: ${String(error)}`);
    retryEarlier = true;
  }
  return scheduledDailyWork({ ...input, retryEarlier });
}
