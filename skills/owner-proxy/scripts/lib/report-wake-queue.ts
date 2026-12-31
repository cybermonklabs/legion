import { type ProxyFailure, writeFailureCheckpoint } from "./failure-report.ts";
import type { PendingReport } from "./failure-report-journal.ts";
import { planDelivery } from "./failure-report-plan.ts";
import { reportDestination } from "./report-destination.ts";
import type { WakeState } from "./wake-state.ts";

const queues = new WeakMap<WakeState, Map<string, PendingReport>>();

export function beginWakeReports(state: WakeState): void {
  queues.set(state, new Map());
}

export function queuedWakeReports(state: WakeState): ReadonlyMap<string, PendingReport> | undefined {
  return queues.get(state);
}

export async function queueWakeReport(state: WakeState, failure: ProxyFailure): Promise<boolean> {
  const queue = queues.get(state);
  const config = state.runtime.config;
  if (!queue || !config || !failure.item) return false;
  const destination = reportDestination(config);
  const delivery = planDelivery(config, failure, destination, undefined);
  if (!delivery) return false;
  if (
    queue.has(delivery.key) ||
    state.records.some(({ report_batch_members }) =>
      Array.isArray(report_batch_members) && report_batch_members.includes(delivery.key)
    )
  ) return true;
  const queuedAt = JSON.stringify([state.at, state.runtime.session]);
  await writeFailureCheckpoint(config, failure, destination, delivery, queuedAt);
  queue.set(delivery.key, {
    retryOf: delivery.key,
    omitted: false,
    queuedAt,
    failure,
    previous: {
      ownerDelivered: false,
      destination,
      deliveryKey: delivery.key,
      deliveryBody: delivery.body,
      locallyRecorded: true,
      pending: ["owner"],
    },
  });
  state.reports.push(failure);
  return true;
}
