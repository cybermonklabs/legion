import { timestampMicros } from "./timestamp.ts";

const settleMargin = 10 * 60_000;

export function withinDailyCut(value: string, to: Date): boolean {
  const at = timestampMicros(value);
  return at !== undefined && at <= BigInt(+to) * 1_000n;
}

export interface DailySourceCheckpoint {
  id: number;
  at: string;
}

export interface DailyRunInput {
  sourceStart: Date;
  from: Date;
  to: Date;
  after?: number;
  checkpoint?: DailySourceCheckpoint;
}

interface SettledSourcePrefix {
  head: number;
  through: number | undefined;
  complete: boolean;
}

function timestamp(value: unknown) {
  if (typeof value !== "string") return;
  const at = new Date(value);
  if (Number.isFinite(+at)) return at;
}

function eventCursor(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

export function dailyRunInput(
  records: readonly Record<string, unknown>[],
  owner: string,
  runStartedAt: Date,
  settled?: SettledSourcePrefix
): DailyRunInput {
  const to = new Date(+runStartedAt - settleMargin);
  const fallback = new Date(runStartedAt);
  fallback.setUTCDate(fallback.getUTCDate() - 1);
  fallback.setUTCHours(0, 0, 0, 0);
  let anchor: Date | undefined;
  let legacy: number | undefined;
  let saved: { at: Date; id: number } | undefined;
  for (const record of records) {
    if (record.learning_owner !== owner) continue;
    if (record.type === "learning_source") anchor ??= timestamp(record.source_from);
    const id = record.source_cursor;
    if (record.type !== "learning_day" || !eventCursor(id)) continue;
    if (record.source_cursor_at === undefined) {
      legacy = Math.max(legacy ?? 0, id);
      continue;
    }
    const at = timestamp(record.source_cursor_at);
    if (at && (!saved || +at > +saved.at || (+at === +saved.at && id > saved.id)))
      saved = { at, id };
  }

  const sourceStart = anchor ?? new Date(Math.min(+fallback, +(saved?.at ?? fallback)));
  const from = saved?.at ?? sourceStart;
  const after = saved?.id ?? legacy;
  const { head, through, complete } = settled ?? {};
  const checkpoint =
    complete &&
    eventCursor(head) &&
    head > 0 &&
    eventCursor(through) &&
    through <= head &&
    through >= (after ?? 0) &&
    +from < +to
      ? { id: through, at: to.toISOString() }
      : undefined;
  return { sourceStart, from, to, after, checkpoint };
}
