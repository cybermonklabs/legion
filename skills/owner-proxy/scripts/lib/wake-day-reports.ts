import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";
import { DispatchLedgerCreateUnknown, unconfirmedProjectDayCreates } from "./ledger-day-create.ts";
import { reportUnknownDispatchCreate } from "./report-unknown-create.ts";
import { appendRunReportOnce } from "./run-report-file.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

export function wakeDayReports(config: ProxyConfig, ledgerRef: string, ledger: Ledger) {
  const attempted = new Set<string>();

  async function report(original: { key: string; target: string; committed: boolean }) {
    const { key, target, committed } = original;
    checkWakeDeadline();
    if (attempted.has(key)) return;
    attempted.add(key);
    try {
      if (committed) {
        await appendRunReportOnce({
          type: "report",
          kind: "proxy",
          state: "committed_unattributed",
          failure_type: "dispatch_committed_unattributed",
          failure_key: key,
          failure_item: target,
          write_operation: "project_day_create",
          at: new Date().toISOString(),
        });
      }
      await reportUnknownDispatchCreate(config, original);
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      console.error(`Could not send the uncertainty notice for ${target}`);
    }
  }

  async function append(entry: ProxyEntry, ifLatest?: string) {
    checkWakeDeadline();
    try {
      return await ledger.append(entry, { ifLatest });
    } catch (error) {
      if (error instanceof DispatchLedgerCreateUnknown) await report(error);
      throw error;
    }
  }

  async function recover() {
    try {
      for await (const original of unconfirmedProjectDayCreates(ledgerRef)) {
        await report(original);
      }
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      console.error(
        `Could not inspect the project-day create checkpoints for ${ledgerRef}: ${String(error)}`
      );
    }
  }

  return { append, recover };
}
