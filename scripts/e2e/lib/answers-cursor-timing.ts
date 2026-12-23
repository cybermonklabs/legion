export interface TimedAnswersRead {
  readonly after: boolean;
  readonly body: unknown;
  readonly group: string;
  readonly status: number;
}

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
