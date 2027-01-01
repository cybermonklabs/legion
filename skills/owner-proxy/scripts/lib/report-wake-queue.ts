import { dispatchCreateKey } from "./commands.ts";
import type { ProxyFailure, ReportConfig } from "./failure-report.ts";
import { type PendingReport, reportDeliveryScope } from "./failure-report-journal.ts";
import { planDelivery } from "./failure-report-plan.ts";
import { reportFilePath } from "./report-destination.ts";
import { writeFailureCheckpoint } from "./report-records.ts";
import { wakeDeadlineSignal } from "./wake-deadline.ts";
import type { WakeState } from "./wake-state.ts";

interface ReportQueue {
  at: string;
  reports: Map<string, PendingReport>;
  savedReplays: Map<string, PendingReport>;
  reservedSlots: number;
  flushed: boolean;
}

const queues = new WeakMap<AbortSignal, ReportQueue>();

export function prepareWakeReports(at: string): void {
  const scope = wakeDeadlineSignal();
  if (scope && !queues.has(scope)) {
    queues.set(scope, {
      at,
      reports: new Map(),
      savedReplays: new Map(),
      reservedSlots: 0,
      flushed: false,
    });
  }
}

export function wakeReportQueue(): ReportQueue | undefined {
  const scope = wakeDeadlineSignal();
  return scope ? queues.get(scope) : undefined;
}

export function wakeReportSlotsRemaining(config: ReportConfig): number {
  return Math.max(0, (config.report_ceiling ?? 3) - (wakeReportQueue()?.reservedSlots ?? 0));
}

export function reserveWakeReportSlot(config: ReportConfig): boolean {
  const queue = wakeReportQueue();
  if (!queue) return true;
  if (!wakeReportSlotsRemaining(config)) return false;
  queue.reservedSlots++;
  return true;
}

async function saveWakeFailure(
  config: ReportConfig,
  failure: ProxyFailure,
  queue: ReportQueue | undefined,
  lockWaitSeconds?: number
): Promise<boolean> {
  const destination = config.report_to;
  if (!destination) return false;
  const delivery = reportFilePath(destination)
    ? {
        key: dispatchCreateKey(
          "file-failure",
          reportDeliveryScope(config, destination),
          failure.key ?? JSON.stringify(failure)
        ),
        body: failure.message,
      }
    : planDelivery(config, failure, destination, undefined);
  if (!delivery) return false;
  if (queue?.reports.has(delivery.key)) return true;
  const queuedAt = queue?.at ?? failure.at;
  await writeFailureCheckpoint(config, failure, destination, delivery, queuedAt, lockWaitSeconds);
  queue?.reports.set(delivery.key, {
    retryOf: delivery.key,
    queuedAt,
    failure,
    previous: { ownerDelivered: false, deliveryKey: delivery.key, pending: ["owner"] },
  });
  return true;
}

export function queueFailureForWake(
  config: ReportConfig,
  failure: ProxyFailure,
  lockWaitSeconds?: number
): Promise<boolean> {
  return saveWakeFailure(config, failure, wakeReportQueue(), lockWaitSeconds);
}

export function stageWakeFailure(config: ReportConfig, failure: ProxyFailure): Promise<boolean> {
  const queue = wakeReportQueue();
  return queue ? saveWakeFailure(config, failure, queue) : Promise.resolve(false);
}

export async function queueWakeReport(state: WakeState, failure: ProxyFailure): Promise<boolean> {
  const config = state.runtime.config;
  if (!config || !(await stageWakeFailure(config, failure))) return false;
  state.reports.push(failure);
  return true;
}
