import type { ProxyConfig } from "../../lib/config.ts";
import { recordDispatchCommittedUnattributed } from "../../lib/dispatch-committed-unattributed.ts";
import { proxySession } from "../../lib/failure-report.ts";
import { openLedger } from "../../lib/ledger.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import {
  appendRunReportOnce,
  readRunReportRows,
  withRunReport,
} from "../../lib/run-report-file.ts";
import { requireDispatchSession } from "./identity.ts";
import type { FollowRecord } from "./records.ts";
import type { FollowWrite } from "./types.ts";
import { readFollowWrite } from "./write-record.ts";

const committedType = "dispatch_committed_unattributed";

export function committedFollowFailure({ key, item }: FollowWrite) {
  return {
    type: committedType,
    key: `${committedType}:${key}`,
    item,
    message: `Dispatch committed the follow-through write for ${item} without a receipt the proxy could verify.`,
  };
}

export async function reconcileCommittedFollowReports(
  records: readonly FollowRecord[],
  config: ProxyConfig,
  onFailure?: (key: string, error: unknown) => Promise<void>
) {
  const pending = new Map<string, FollowWrite>();
  for (const entry of records) {
    if (entry.type !== "followed" || entry.state !== "committed_unattributed") continue;
    const write = readFollowWrite(entry);
    if (write) pending.set(`follow-through:${write.key}`, write);
  }
  if (pending.size === 0) return;
  const journaled = await withRunReport(true, async (file) => {
    const rows = await readRunReportRows(file);
    return new Set(rows.filter((row) => row.type === committedType).map((row) => row.failure_key));
  });
  const reports = new Map(
    records
      .filter(
        (row) =>
          row.type === "report" &&
          row.state === "committed_unattributed" &&
          row.failure_type === committedType
      )
      .map((row) => [row.failure_key, row] as const)
  );
  for (const [key, write] of pending) {
    if (journaled.has(key)) continue;
    try {
      const report = reports.get(key);
      if (report) {
        await appendRunReportOnce({ ...report, type: committedType, key, failure_key: key });
      } else {
        const location = requireCurrentLedger(config);
        const session = proxySession();
        if (location.startsWith("dispatch://")) await requireDispatchSession(session);
        await recordDispatchCommittedUnattributed(openLedger(location), { ...write, key, session });
      }
    } catch (error) {
      if (!onFailure) throw error;
      await onFailure(key, error);
    }
  }
}
