import type { FileHandle } from "node:fs/promises";
import type { ProxyConfig } from "./config.ts";
import {
  readReportRows,
  readReportText,
  runReportPath,
  withRunReport,
} from "./run-report-storage.ts";

export {
  type DailyPublicationJournal,
  withDailyPublicationDelivery,
} from "./daily-publication-journal.ts";
export { runReportPath } from "./run-report-storage.ts";

export interface DailyRunReport {
  type: "daily_report";
  stream: string;
  day: string;
  at: string;
  acts: number;
  act_keys: string[];
  correction_entry_ids: string[];
  feedback_event_ids?: number[];
  body: string;
  owner: string;
  session?: string;
  destination?: string;
}

export function dailyReportStream(config: Pick<ProxyConfig, "path" | "owner">) {
  return JSON.stringify([config.path, config.owner.email.toLowerCase()]);
}

async function readDailyReports(file: FileHandle, stream: string) {
  const reports: DailyRunReport[] = [];
  for (const row of await readReportRows(file)) {
    if (row?.type !== "daily_report" || row.stream !== stream) continue;
    const correctionEntryIds = row.correction_entry_ids ?? [];
    const feedbackEventIds = row.feedback_event_ids ?? [];
    if (
      typeof row.day !== "string" ||
      typeof row.at !== "string" ||
      typeof row.body !== "string" ||
      typeof row.owner !== "string" ||
      !Array.isArray(row.act_keys) ||
      !row.act_keys.every((key) => typeof key === "string") ||
      row.acts !== row.act_keys.length ||
      !Array.isArray(correctionEntryIds) ||
      !correctionEntryIds.every((id) => typeof id === "string") ||
      !Array.isArray(feedbackEventIds) ||
      !feedbackEventIds.every((id) => typeof id === "number" && Number.isSafeInteger(id) && id > 0)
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
      feedback_event_ids: feedbackEventIds,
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

export interface DailyRunReview {
  day: string;
  body: string;
  destination?: string | null;
  to?: string;
}

function dailyRunReview(row: Record<string, unknown>): DailyRunReview {
  const { day, body, destination, to } = row;
  if (
    typeof day !== "string" ||
    !/^\d{4}-\d{2}-\d{2}$/.test(day) ||
    !Number.isFinite(Date.parse(day)) ||
    typeof body !== "string" ||
    (destination !== undefined && destination !== null && typeof destination !== "string") ||
    (to !== undefined && (typeof to !== "string" || !Number.isFinite(Date.parse(to))))
  )
    throw new Error(`Invalid daily review in ${runReportPath()}`);
  return { day, body, destination, to };
}

function legacyReviewBelongsToLedger(
  row: Record<string, unknown>,
  entryIds?: ReadonlySet<string>,
  owner?: string
): boolean {
  if (
    !entryIds ||
    owner === undefined ||
    row.stream !== undefined ||
    row.owner !== owner ||
    typeof row.body !== "string"
  )
    return false;
  const sections = [...row.body.matchAll(/^## Review ([0-7][0-9A-HJKMNP-TV-Z]{25})$/gm)];
  return sections.length > 0 && sections.every(([, id]) => entryIds.has(id ?? ""));
}

export function readDailyRunReviews(
  stream: string,
  entryIds?: ReadonlySet<string>,
  owner?: string
): Promise<DailyRunReview[]> {
  return withRunReport(true, async (file) => {
    const byDay = new Map<string, DailyRunReview>();
    const legacyByDay = new Map<string, DailyRunReview | null>();
    for (const row of await readReportRows(file)) {
      if (row?.type !== "daily_review") continue;
      if (row.stream === stream) {
        const review = dailyRunReview(row);
        if (!byDay.has(review.day)) byDay.set(review.day, review);
      } else if (legacyReviewBelongsToLedger(row, entryIds, owner)) {
        const review = dailyRunReview(row);
        legacyByDay.set(review.day, legacyByDay.has(review.day) ? null : review);
      }
    }
    for (const [day, review] of legacyByDay) {
      if (review && !byDay.has(day)) byDay.set(day, review);
    }
    return [...byDay.values()];
  });
}

export function saveDailyRunReview(
  identity: Omit<DailyRunReview, "body"> & { stream: string; owner: string },
  entryIds: ReadonlySet<string>,
  render: () => string | undefined
): Promise<string | undefined> {
  return withRunReport(true, async (file) => {
    const reviews = (await readReportRows(file)).filter(
      (row) => row?.type === "daily_review" && row.day === identity.day
    );
    const previous = reviews.find((row) => row?.stream === identity.stream);
    if (previous) return dailyRunReview(previous).body;
    const legacyBodies = reviews.flatMap((row) =>
      row && legacyReviewBelongsToLedger(row, entryIds, identity.owner)
        ? [dailyRunReview(row).body]
        : []
    );
    const body = legacyBodies.length === 1 ? legacyBodies[0] : render();
    if (body === undefined) return;
    await file.writeFile(`${JSON.stringify({ type: "daily_review", ...identity, body })}\n`);
    await file.sync();
    return body;
  });
}

export function withDailyReportDelivery<T>(deliver: () => Promise<T>): Promise<T> {
  return withRunReport(false, deliver, `${runReportPath()}.delivery.lock`);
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
  record: { type: string; failure_key: string } & Record<string, unknown>
): Promise<void> {
  return withRunReport(true, async (file) => {
    const rows = await readReportRows(file);
    const type = runFailureType(record);
    if (
      rows.some(
        (row) => row && runFailureType(row) === type && row.failure_key === record.failure_key
      )
    )
      return;
    await file.writeFile(`${JSON.stringify(record)}\n`);
    await file.sync();
  });
}

export function appendActRunReport(key: string, record: Record<string, unknown>): Promise<void> {
  return withRunReport(true, async (file) => {
    if ((await readReportRows(file)).some((row) => row?.key === key)) return;
    await file.writeFile(`${JSON.stringify({ ...record, key })}\n`);
    await file.sync();
  });
}
