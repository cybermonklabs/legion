import { dispatchCreateKey } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import {
  readLearning,
  type ScopedLearningEvent,
  scopedLearningEvents,
} from "./learning-daily-events.ts";
import { DailyReadFailure } from "./learning-daily-history-read.ts";
import {
  type LearningDispatchCreate,
  LearningUnattributedError,
} from "./learning-dispatch-create.ts";
import { appendRunReportOnce } from "./run-report-file.ts";

const requestKeyTtlMs = 24 * 60 * 60 * 1000;
const unknownFailure = "dispatch_write_unknown";

export async function recordDailyWriteAttempt(
  write: LearningDispatchCreate,
  attempts: readonly ProxyEntry[],
  session: string,
  save: (fields: Record<string, unknown>) => Promise<ProxyEntry>
) {
  const last = attempts.at(-1);
  const previous = typeof last?.request_key === "string" ? last.request_key : write.key;
  const since =
    typeof last?.request_key_since === "string" ? last.request_key_since : attempts[0]?.at;
  const now = new Date();
  const expired = since !== undefined && +now - Date.parse(since) >= requestKeyTtlMs;
  const key = expired ? dispatchCreateKey("learning-daily-resend", write.key, previous) : previous;
  if (
    write.operation === "learning_daily_approval" ||
    !last ||
    expired ||
    last.session !== session
  ) {
    await save({
      request_key: key,
      request_key_since: expired || since === undefined ? now.toISOString() : since,
    });
  }
  return key;
}

export async function recoverDailyWrite<T>(
  { records, append }: LearningJournal,
  write: LearningDispatchCreate,
  lookup: () => Promise<T | undefined>
): Promise<T | undefined> {
  const previous = records.find(
    (row) =>
      row.type === "report" && row.failure_type === unknownFailure && row.failure_key === write.key
  );
  if (previous)
    await appendRunReportOnce({ ...previous, type: unknownFailure, failure_key: write.key });
  try {
    return await lookup();
  } catch (error) {
    const message = `Could not determine whether Dispatch received the write to ${write.ref}. ${String(error)}`;
    if (!previous) {
      const notice = await append({
        type: "report",
        state: "unknown",
        failure_type: unknownFailure,
        failure_key: write.key,
        failure_item: write.ref,
        write_operation: write.operation,
        message,
      });
      if (!(error instanceof DailyReadFailure && error.terminal))
        await appendRunReportOnce({ ...notice, type: unknownFailure, failure_key: write.key });
    }
    if (error instanceof DailyReadFailure) throw error;
    throw new LearningUnattributedError(message, { cause: error });
  }
}

export function dailyWriteEventHead(root: string, read = readLearning, after = 0) {
  return read(`${root}/events?order=desc&limit=1`, (page) => {
    if (!Array.isArray(page) || page.length > 1)
      throw new UnreadableJudgeFact(`Dispatch did not return the event head for ${root}`);
    if (page.length === 0 && after === 0) return 0;
    const { id, seq } = asObject(page[0]) ?? {};
    if (
      typeof id !== "number" ||
      !Number.isSafeInteger(id) ||
      id < 1 ||
      typeof seq !== "number" ||
      !Number.isSafeInteger(seq) ||
      seq < 1
    )
      throw new UnreadableJudgeFact(`Dispatch did not identify the event head for ${root}`);
    if (seq < after)
      throw new Error(`Dispatch's event head precedes the saved position for ${root}`);
    return seq;
  });
}

export async function* dailyWriteEvents(
  root: string,
  after = 0,
  read = readLearning,
  verify?: (event: ScopedLearningEvent) => void
) {
  const head = await dailyWriteEventHead(root, read, after);
  if (head === after) return;
  yield* scopedLearningEvents(root, after, read, head, verify);
}
