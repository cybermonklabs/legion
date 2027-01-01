import type { ReportConfig } from "../../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import {
  prepareWakeReports,
  reserveWakeReportSlot,
} from "../../../../skills/owner-proxy/scripts/lib/report-wake-queue.ts";
import { withWakeDeadline } from "../../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";

export function withFullR13ReplayBudget<T>(config: ReportConfig, action: () => Promise<T>) {
  return withWakeDeadline({}, async () => {
    prepareWakeReports(new Date().toISOString());
    for (let slot = 1; slot <= 3; slot++) {
      if (!reserveWakeReportSlot(config)) {
        throw new Error(`Fixture could not reserve failure replay slot ${slot}`);
      }
    }
    if (reserveWakeReportSlot(config)) {
      throw new Error("Fixture admitted a fourth failure replay at ceiling three");
    }
    return action();
  });
}
