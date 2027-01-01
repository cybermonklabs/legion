import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import {
  type DailyRunReport,
  type DailyRunReview,
  dailyReportStream,
  readDailyRunReports,
  readDailyRunReviews,
} from "./daily-run-report-file.ts";
import type { ProxyEntry } from "./entry.ts";

const DAY_MS = 24 * 60 * 60_000;

export interface DailyWindow {
  day: string;
  from: Date;
  to: Date;
}

export function windowForDay(day: string, reviewAt: string): DailyWindow {
  const to = new Date(`${day}T${reviewAt.slice(0, 5)}:00Z`);
  return { day, from: new Date(to.getTime() - DAY_MS), to };
}

export function dailyWindow(now: Date, reviewAt: string): DailyWindow | undefined {
  const window = windowForDay(now.toISOString().slice(0, 10), reviewAt);
  if (now < window.to) return;
  return window;
}

export function completedDailyReports(records: readonly ProxyEntry[], currentDestination?: string) {
  const completed = new Map<string, ProxyEntry>();
  for (const entry of records) {
    if (
      entry.type === "daily_report" &&
      typeof entry.day === "string" &&
      (entry.state === "sent" ||
        entry.state === "local" ||
        entry.state === "unknown" ||
        entry.state === "refused" ||
        entry.state === "destination_notice_pending")
    ) {
      completed.set(entry.day, entry);
      if (
        entry.state === "refused" &&
        currentDestination &&
        entry.destination !== currentDestination
      ) {
        completed.delete(entry.day);
      }
    }
  }
  return completed;
}

export function dueDailyReportWindows(
  config: Pick<ProxyConfig, "review_at" | "report_to">,
  records: readonly ProxyEntry[],
  now: Date,
  reports: readonly DailyRunReport[],
  reviews: readonly DailyRunReview[]
): DailyWindow[] {
  return dueDailyWindows(
    config,
    records,
    now,
    completedDailyReports(records, config.report_to),
    reports,
    reviews
  );
}

export function dueDailyReviewWindows(
  config: Pick<ProxyConfig, "review_at">,
  records: readonly ProxyEntry[],
  now: Date,
  reviews: readonly DailyRunReview[]
): DailyWindow[] {
  return dueDailyWindows(config, records, now, completedDailyReviews(records), reviews, reviews);
}

function dueDailyWindows(
  config: Pick<ProxyConfig, "review_at">,
  records: readonly ProxyEntry[],
  now: Date,
  completed: ReadonlyMap<string, ProxyEntry>,
  saved: readonly { day: string }[],
  reviews: readonly DailyRunReview[]
): DailyWindow[] {
  const today = now.toISOString().slice(0, 10);
  let first = today;
  for (const row of records) {
    const day =
      row.type === "start" && row.kind === "proxy"
        ? row.at.slice(0, 10)
        : (row.type === "daily_report" || row.type === "daily_review") &&
            typeof row.day === "string"
          ? row.day
          : undefined;
    if (day && day < first && /^\d{4}-\d{2}-\d{2}$/.test(day) && Number.isFinite(Date.parse(day)))
      first = day;
  }
  for (const { day } of [...saved, ...reviews]) {
    if (day < first && /^\d{4}-\d{2}-\d{2}$/.test(day) && Number.isFinite(Date.parse(day)))
      first = day;
  }
  const savedDays = new Set(saved.map(({ day }) => day));
  const reviewBoundaries = new Map(reviews.map(({ day, to }) => [day, to]));
  const due: DailyWindow[] = [];
  for (let date = Date.parse(first); date <= Date.parse(today); date += DAY_MS) {
    const day = new Date(date).toISOString().slice(0, 10);
    if (completed.has(day)) continue;
    const savedTo = reviewBoundaries.get(day);
    const to = savedTo ? new Date(savedTo) : windowForDay(day, config.review_at).to;
    if (to <= now || savedDays.has(day)) {
      due.push({ day, from: new Date(to.getTime() - DAY_MS), to });
    }
  }
  return due;
}

export function completedDailyReviews(records: readonly ProxyEntry[]) {
  const completed = new Map<string, ProxyEntry>();
  for (const entry of records) {
    if (
      entry.type === "daily_review" &&
      typeof entry.day === "string" &&
      (entry.state === "sent" ||
        entry.state === "local" ||
        entry.state === "empty" ||
        entry.state === "unknown" ||
        entry.state === "committed_unattributed")
    ) {
      completed.set(entry.day, entry);
    }
  }
  return completed;
}

export async function unfinishedDailyReviews(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  now: Date
) {
  const today = now.toISOString().slice(0, 10);
  const completed = completedDailyReviews(records);
  const saved = await readDailyRunReviews(
    dailyReportStream(config),
    new Set(records.map(({ id }) => id)),
    config.owner.github
  );
  return saved
    .filter(({ day }) => day <= today && !completed.has(day))
    .sort((left, right) => left.day.localeCompare(right.day));
}

export function scheduledDailyWork({
  config,
  records,
  now,
  retryEarlier = false,
  pendingReview,
  pendingReport,
}: {
  config: Pick<ProxyConfig, "review_at" | "report_to">;
  records: readonly ProxyEntry[];
  now: Date;
  retryEarlier?: boolean;
  pendingReview?: DailyWindow;
  pendingReport?: DailyWindow;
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
  const today = dailyWindow(now, config.review_at);
  let window =
    today &&
    (!completedDailyReports(records, config.report_to).has(today.day) ||
      !completedDailyReviews(records).has(today.day))
      ? today
      : undefined;
  window ??= pendingReview;
  window ??= pendingReport;
  if (!window && retryEarlier) {
    const yesterday = new Date(now.getTime() - DAY_MS).toISOString().slice(0, 10);
    window = windowForDay(yesterday, config.review_at);
  }
  if (!window) return work;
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
  let retryEarlier = false;
  let pendingReview: DailyWindow | undefined;
  let pendingReport: DailyWindow | undefined;
  try {
    const reviews = await unfinishedDailyReviews(config, records, now);
    [pendingReview] = dueDailyReviewWindows(config, records, now, reviews);
    const saved = await readDailyRunReports(dailyReportStream(config));
    [pendingReport] = dueDailyReportWindows(config, records, now, saved, reviews);
  } catch (error) {
    console.error(`Could not read saved daily work: ${String(error)}`);
    retryEarlier = true;
  }
  return scheduledDailyWork({ ...input, pendingReview, pendingReport, retryEarlier });
}
