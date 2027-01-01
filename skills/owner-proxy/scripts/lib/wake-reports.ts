import { savedFailurePost } from "./failure-delivery.ts";
import { isLegacyActNoticeReport } from "./failure-notice.ts";
import {
  type ProxyFailure,
  type ReportProgress,
  reportFields,
  reportTargets,
} from "./failure-report.ts";
import { recoverReportJournal } from "./failure-report-recovery.ts";
import { reportFilePath } from "./report-destination.ts";
import { pendingReports, reportAliases } from "./report-pending.ts";
import { queueWakeReport, wakeReportQueue } from "./report-wake-queue.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import type { WakeState } from "./wake-state.ts";

export { pendingReports } from "./report-pending.ts";
export { prepareWakeReports } from "./report-wake-queue.ts";

export async function sendWakeReport(
  state: WakeState,
  failure: ProxyFailure,
  previous?: ReportProgress,
  retryOf?: string
): Promise<void> {
  checkWakeDeadline();
  if (!previous && (await queueWakeReport(state, failure))) return;
  const attempt = await state.runtime.report(failure, previous).catch((error: unknown) => {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return {
      ...previous,
      ownerDelivered: previous?.ownerDelivered ?? false,
      pending: previous?.pending ?? reportTargets,
      errors: [error instanceof Error ? error.message : String(error)],
    };
  });
  if (!(previous?.ownerUnknown && attempt.ownerUnknown)) {
    await state.append(reportFields(failure, attempt, retryOf));
  }
  if (!previous?.planned) state.reports.push(failure);
}

export async function retryWakeReports(
  state: WakeState,
  include: (failure: ProxyFailure) => boolean = () => true
): Promise<void> {
  const config = state.runtime.config;
  const file = reportFilePath(config?.report_to);
  const queue = wakeReportQueue();
  if (file && !queue) return;
  const recovery = config ? await recoverReportJournal(config, state.records) : undefined;
  const aliases = reportAliases(state.records);
  const recorded = new Set(aliases.values());
  const reports = [
    ...[
      ...pendingReports(
        state.records.filter(
          (row) => row.delivery_planned !== true && !isLegacyActNoticeReport(row)
        ),
        false,
        recovery?.legacyMessages
      ),
    ].map((row) => {
      const checkpoint = row.previous.deliveryKey
        ? recovery?.checkpoints.get(row.previous.deliveryKey)
        : undefined;
      return checkpoint ? { ...row, previous: { ...row.previous, ...checkpoint } } : row;
    }),
    ...(recovery?.reports ?? []).filter(
      ({ queuedAt, previous }) =>
        !(queue && queuedAt) && (!previous.deliveryKey || !recorded.has(previous.deliveryKey))
    ),
  ];
  const original = new Map(
    [...pendingReports(state.records, true, recovery?.legacyMessages)].map((row) => [
      aliases.get(row.retryOf) ?? row.retryOf,
      row.failure,
    ])
  );
  const allowed = reports.filter(
    ({ failure }) =>
      include(failure) ||
      failure.batchMembers?.some((id) => {
        const member = original.get(aliases.get(id) ?? id);
        return member !== undefined && include(member);
      })
  );
  for (const row of allowed) {
    const { failure, previous, retryOf } = row;
    if (!queue || !config) {
      if (!file) await sendWakeReport(state, failure, previous, retryOf);
      continue;
    }
    const saved = await savedFailurePost(previous.destination, previous.deliveryKey);
    if (!saved) {
      if (previous.pending.includes("owner")) {
        await queueWakeReport(state, { ...failure, recoveredReport: retryOf });
      }
      continue;
    }
    if (file) continue;
    const identity = JSON.stringify([previous.destination, previous.deliveryKey]);
    queue.savedReplays.set(identity, row);
  }
}
