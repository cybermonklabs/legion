import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { type ProxyEntry, registerEntryType } from "./entry.ts";

const DAY_MS = 24 * 60 * 60_000;

export interface DailyWindow {
  day: string;
  from: Date;
  to: Date;
}

for (const type of [
  "daily_review",
  "daily_report",
  "review_unreviewed",
  "review_withdrawn",
  "review_repaired",
]) {
  registerEntryType(type, () => undefined);
}

export function dailyWindow(now: Date, reviewAt: string): DailyWindow | undefined {
  const day = now.toISOString().slice(0, 10);
  const to = new Date(`${day}T${reviewAt.slice(0, 5)}:00Z`);
  if (now < to) return;
  return { day, from: new Date(to.getTime() - DAY_MS), to };
}

export function scheduledDailyWork({
  config,
  records,
  now,
}: {
  config: Pick<ProxyConfig, "review_at">;
  records: readonly ProxyEntry[];
  now: Date;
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
  const window = dailyWindow(now, config.review_at);
  if (
    !window ||
    records.some(
      (entry) => entry.type === "daily_report" && entry.day === window.day && entry.state === "sent"
    )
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
