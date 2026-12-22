/** What includeAnswersTiming reads of one answers read of answers-cursor.ts. */
export interface TimedAnswersRead {
  readonly after: boolean;
  readonly body: unknown;
  readonly group: string;
  readonly status: number;
}

/** Whether `read` counts toward the least db_ms of `group` in answers-cursor.ts's db-ms step: a read
 *  of that group that answered 200 and, for an after read, named a change. A read that touched
 *  nothing returns before the render, so an after read the outbox had not caught up for would be
 *  the cheapest of its group and hide the render's cost; only after-nothing-new names nothing by
 *  design, and a full read always renders. */
export function includeAnswersTiming(read: TimedAnswersRead, group: string): boolean {
  if (read.group !== group || read.status !== 200) return false;
  if (!read.after || group === "after-nothing-new") return true;
  const body = read.body as { changed?: unknown; removed?: unknown } | null | undefined;
  return (
    Array.isArray(body?.changed) &&
    Array.isArray(body?.removed) &&
    body.changed.length + body.removed.length > 0
  );
}
