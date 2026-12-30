import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { reportUnknownDispatchCreate } from "./failure-report-journal.ts";
import type { Ledger } from "./ledger.ts";
import { DispatchLedgerCreateUnknown, expiredProjectDayCreates } from "./ledger-day-create.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

export function wakeDayReports(config: ProxyConfig, ledgerRef: string, ledger: Ledger) {
  const attempted = new Set<string>();

  async function report({ key, target }: { key: string; target: string }) {
    checkWakeDeadline();
    if (attempted.has(key)) return;
    attempted.add(key);
    try {
      await reportUnknownDispatchCreate(config, { key, target });
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      console.error(`Could not send the uncertainty notice for ${target}`);
    }
  }

  async function append(entry: ProxyEntry) {
    checkWakeDeadline();
    try {
      return await ledger.append(entry);
    } catch (error) {
      if (error instanceof DispatchLedgerCreateUnknown) await report(error);
      throw error;
    }
  }

  async function recover() {
    try {
      for await (const original of expiredProjectDayCreates(ledgerRef)) {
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
