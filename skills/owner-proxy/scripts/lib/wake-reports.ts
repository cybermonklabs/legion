import { isActNotice } from "./failure-notice.ts";
import {
  type ProxyFailure,
  type ReportProgress,
  type ReportTarget,
  reportFields,
  reportTargets,
} from "./failure-report.ts";
import type { WakeEntry, WakeState } from "./wake-state.ts";

export async function sendWakeReport(
  state: WakeState,
  failure: ProxyFailure,
  previous?: ReportProgress,
  retryOf?: string
): Promise<void> {
  if (state.runtime.reportNotice && failure.key && isActNotice(failure)) {
    const entry = await state.runtime.reportNotice(failure);
    if (entry) {
      state.records.push(entry);
      state.reports.push(failure);
    }
    return;
  }
  const attempt = await state.runtime.report(failure, previous).catch((error: unknown) => ({
    ownerDelivered: previous?.ownerDelivered ?? false,
    ownerReceipt: previous?.ownerReceipt,
    askId: previous?.askId,
    pending: previous?.pending ?? reportTargets,
    errors: [error instanceof Error ? error.message : String(error)],
  }));
  await state.append(reportFields(failure, attempt, retryOf));
  state.reports.push(failure);
}

function reportTarget(value: unknown): value is ReportTarget {
  return reportTargets.some((target) => target === value);
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function* pendingReports(records: readonly WakeEntry[]) {
  const latest = new Map<string, WakeEntry>();
  for (const entry of records) {
    if (entry.type === "report" && Array.isArray(entry.delivery_pending)) {
      latest.set(text(entry.report_retry_of) ?? entry.id, entry);
    }
  }
  for (const [retryOf, entry] of latest) {
    const type = text(entry.failure_type);
    const message = text(entry.message);
    const pending = (entry.delivery_pending as unknown[]).filter(reportTarget);
    if (
      entry.delivery_omitted === true &&
      entry.owner_delivered === false &&
      !pending.includes("owner")
    ) {
      pending.push("owner");
    }
    if (!type || message === undefined || !pending.length) continue;
    yield {
      retryOf,
      failure: {
        type,
        message,
        at: text(entry.failure_at) ?? entry.at,
        kind: text(entry.failure_kind),
        item: text(entry.failure_item),
        key: text(entry.attempted_key),
        session: text(entry.failure_session),
      },
      previous: {
        ownerDelivered:
          typeof entry.owner_delivered === "boolean"
            ? entry.owner_delivered
            : entry.state === "reported",
        ownerReceipt: text(entry.owner_receipt),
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
  for (const { failure, previous, retryOf } of pendingReports(state.records)) {
    if (include(failure)) await sendWakeReport(state, failure, previous, retryOf);
  }
}
