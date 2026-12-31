import {
  type ProxyFailure,
  type ReportProgress,
  type ReportTarget,
  reportFields,
  reportTargets,
} from "./failure-report.ts";
import { type PendingReport, planBatches, unrecordedReports } from "./failure-report-journal.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import type { WakeEntry, WakeState } from "./wake-state.ts";

export async function sendWakeReport(
  state: WakeState,
  failure: ProxyFailure,
  previous?: ReportProgress,
  retryOf?: string
): Promise<void> {
  checkWakeDeadline();
  const attempt = await state.runtime.report(failure, previous).catch((error: unknown) => {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return {
      ...previous,
      ownerDelivered: previous?.ownerDelivered ?? false,
      pending: previous?.pending ?? reportTargets,
      errors: [error instanceof Error ? error.message : String(error)],
    };
  });
  await state.append(reportFields(failure, attempt, retryOf));
  state.reports.push(failure);
}

function reportTarget(value: unknown): value is ReportTarget {
  return reportTargets.some((target) => target === value);
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function* pendingReports(
  records: readonly WakeEntry[],
  includeBatched = false
): Generator<PendingReport> {
  const latest = new Map<string, WakeEntry>();
  for (const entry of records) {
    if (entry.type === "report" && Array.isArray(entry.delivery_pending)) {
      latest.set(text(entry.report_retry_of) ?? entry.id, entry);
    }
  }
  const batched = new Set(
    [...latest.values()].flatMap(({ report_batch_members }) =>
      Array.isArray(report_batch_members) ? report_batch_members : []
    )
  );
  for (const [retryOf, entry] of latest) {
    if (!includeBatched && batched.has(retryOf)) continue;
    const type = text(entry.failure_type);
    const message = text(entry.message);
    const pending = (entry.delivery_pending as unknown[]).filter(reportTarget);
    if (!type || message === undefined || !pending.length) continue;
    const batchMembers = Array.isArray(entry.report_batch_members)
      ? entry.report_batch_members.filter((id): id is string => typeof id === "string")
      : undefined;
    yield {
      retryOf,
      omitted: entry.delivery_omitted === true,
      failure: {
        type,
        message,
        at: text(entry.failure_at) ?? entry.at,
        kind: text(entry.failure_kind),
        item: text(entry.failure_item),
        key: text(entry.attempted_key),
        session: text(entry.failure_session),
        batchMembers,
      },
      previous: {
        ownerDelivered:
          typeof entry.owner_delivered === "boolean"
            ? entry.owner_delivered
            : entry.state === "reported",
        ownerReceipt: text(entry.owner_receipt),
        destination: text(entry.delivery_destination),
        deliveryKey: text(entry.delivery_key),
        deliveryBody: text(entry.delivery_body),
        locallyRecorded: entry.delivery_route === "local",
        askId: text(entry.ask_id),
        pending,
      },
    };
  }
}

export async function retryWakeReports(
  state: WakeState,
  include: (failure: ProxyFailure) => boolean = () => true
): Promise<void> {
  const config = state.runtime.config;
  const reports = [
    ...pendingReports(state.records),
    ...(config ? await unrecordedReports(config, state.records) : []),
  ];
  const original = new Map(
    [...pendingReports(state.records, true)].map((row) => [row.retryOf, row.failure])
  );
  const groups = new Map<string, PendingReport[]>();
  const retries: PendingReport[] = [];
  for (const row of reports) {
    const { failure, omitted, previous } = row;
    if (
      !include(failure) &&
      !failure.batchMembers?.some((id) => {
        const member = original.get(id);
        return member !== undefined && include(member);
      })
    )
      continue;
    const destination = previous.destination ?? config?.report_to;
    if (omitted && !failure.batchMembers && destination && previous.pending.includes("owner")) {
      const group = groups.get(destination) ?? [];
      group.push(row);
      groups.set(destination, group);
    } else {
      retries.push(row);
    }
  }
  for (const { failure, previous, retryOf } of retries.filter(
    ({ failure }) => failure.batchMembers
  )) {
    await sendWakeReport(state, failure, previous, retryOf);
  }
  const stream = JSON.stringify([config?.ledger ?? "", process.env.DISPATCH_URL ?? ""]);
  for (const [destination, group] of groups) {
    for (const batch of await planBatches(stream, destination, group)) {
      const previous = {
        ownerDelivered: false,
        destination,
        deliveryKey: batch.key,
        pending: ["owner"] as const,
      };
      await state.append(reportFields(batch, { ...previous, errors: [] }, batch.key));
      await sendWakeReport(state, batch, previous, batch.key);
    }
  }
  for (const { failure, previous, retryOf } of retries.filter(
    ({ failure }) => !failure.batchMembers
  )) {
    await sendWakeReport(state, failure, previous, retryOf);
  }
}
