import { z } from "zod";
import { compareReplayTimes } from "./replay-time";

const RETRY_WINDOW_MS = 30 * 60_000;
const Read = z.object({ operation: z.string(), servedAt: z.iso.datetime({ offset: true }) });
type Read = z.infer<typeof Read>;

export const RetryCheckpoint = z.object({
  runIdentity: z.string(),
  failures: z.array(
    z.object({
      item: z.string(),
      read: Read.optional(),
      reason: z.string(),
      firstFailedAt: z.iso.datetime(),
      lastFailedAt: z.iso.datetime(),
    })
  ),
});
export type RetryFailure = z.infer<typeof RetryCheckpoint>["failures"][number];

export function sameRetryRead(left: Read, right: Read) {
  return (
    left.operation === right.operation && compareReplayTimes(left.servedAt, right.servedAt) === 0
  );
}

export function updateRetryFailures(
  previous: readonly RetryFailure[],
  item: string,
  at: string,
  observation: {
    served?: readonly Read[];
    skipped?: readonly Read[];
    failed: readonly Pick<RetryFailure, "read" | "reason">[];
  }
) {
  const served = (read: Read) => observation.served?.some((row) => sameRetryRead(row, read));
  const same = (left?: Read, right?: Read) =>
    left && right ? sameRetryRead(left, right) : left === right;
  const pending = previous.filter((row) => row.item !== item || (row.read && !served(row.read)));
  const expired: RetryFailure[] = [];
  for (const { read, reason } of observation.failed) {
    if (read && served(read)) continue;
    const index = pending.findIndex((row) => row.item === item && same(row.read, read));
    const prior = previous.find((row) => row.item === item && same(row.read, read));
    const failure = {
      item,
      read,
      reason,
      firstFailedAt: prior?.firstFailedAt ?? at,
      lastFailedAt: at,
    };
    if (index === -1) pending.push(failure);
    else pending[index] = failure;
    if (Date.parse(at) - Date.parse(failure.firstFailedAt) >= RETRY_WINDOW_MS)
      expired.push(failure);
  }
  for (const read of observation.skipped ?? []) {
    const failure = pending.find(
      (row) => row.item === item && row.read && sameRetryRead(row.read, read)
    );
    if (failure && Date.parse(at) - Date.parse(failure.firstFailedAt) >= RETRY_WINDOW_MS)
      expired.push(failure);
  }
  return { pending, expired };
}
