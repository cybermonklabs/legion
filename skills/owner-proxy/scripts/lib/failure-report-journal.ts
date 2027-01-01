import type { ProxyFailure, ReportConfig, ReportProgress } from "./failure-report.ts";
import { normalizeLedgerRef } from "./ledger.ts";

export interface PendingReport {
  retryOf: string;
  queuedAt?: string;
  failure: ProxyFailure;
  previous: ReportProgress;
}

export function reportDeliveryScope(config: ReportConfig, issue = config.report_to): string {
  return JSON.stringify([
    config.owner.email.toLowerCase(),
    config.owner.github.toLowerCase(),
    normalizeLedgerRef(config.ledger),
    process.env.DISPATCH_URL ?? "",
    issue,
  ]);
}
