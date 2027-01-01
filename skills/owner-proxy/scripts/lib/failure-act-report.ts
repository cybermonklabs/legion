import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { actNotice, recordedActNoticeKeys } from "./failure-notice.ts";
import type { ProxyFailure, ReportConfig } from "./failure-report.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger, requireReportDestination } from "./lifecycle-location.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";
import type { WakeEntry } from "./wake-state.ts";

export async function recordActNotice(
  config: ReportConfig,
  observed: ProxyFailure,
  ledger: Ledger,
  _localOnly = false
): Promise<ProxyEntry | undefined> {
  const key = observed.key;
  if (!key) throw new Error("An act notice requires its terminal row key");
  const records = await ledger.readDays();
  for (const row of records) {
    const failure = actNotice(row);
    if (failure?.key !== key) continue;
    if (!recordedActNoticeKeys(records).has(key)) await queueFailureForWake(config, failure);
    return;
  }
  throw new Error(`No terminal ledger row owns the notice ${key}`);
}

export async function queueUnrecordedActNotices(
  config: ReportConfig,
  records: readonly WakeEntry[]
): Promise<void> {
  const recorded = recordedActNoticeKeys(records);
  for (const row of records) {
    const failure = actNotice(row);
    if (failure?.key && !recorded.has(failure.key)) await queueFailureForWake(config, failure);
  }
}

export async function requireActReportDestination(config: ProxyConfig): Promise<void> {
  try {
    await requireReportDestination(config);
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    const ledger = openLedger(requireCurrentLedger(config));
    await queueUnrecordedActNotices(config, await ledger.readDays());
    throw error;
  }
}
