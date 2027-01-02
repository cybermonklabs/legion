import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { savedFailurePost } from "./failure-delivery.ts";
import { type PendingReport, reportDeliveryScope } from "./failure-report-journal.ts";
import { recoverReportJournal } from "./failure-report-recovery.ts";
import { planCauseNotices } from "./report-cause-journal.ts";
import { REPORT_ISSUE, reportFilePath } from "./report-destination.ts";
import type { Notice } from "./report-notice.ts";
import { retryDeferredUnknownCreateNotices } from "./report-unknown-create.ts";
import { reserveWakeReportSlot, wakeReportQueue } from "./report-wake-queue.ts";
import {
  appendRunReportOnce,
  ReportLockContention,
  runReportPath,
  withRunReport,
} from "./run-report-file.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";
import { activeJudgmentFailures } from "./wake-judgment-failures.ts";
import { sendWakeReport } from "./wake-reports.ts";
import type { WakeState } from "./wake-state.ts";

export async function flushWakeReports(
  state: WakeState,
  healthy: ReadonlySet<string> = new Set()
): Promise<void> {
  const queue = wakeReportQueue();
  const config = state.runtime.config;
  if (
    !queue ||
    queue.flushed ||
    !config ||
    !(reportFilePath(config.report_to) || REPORT_ISSUE.test(config.report_to))
  )
    return;
  const scope = dispatchCreateKey("failure-cause-scope", reportDeliveryScope(config, ""));
  await withRunReport(
    false,
    async () => {
      if (queue.flushed) return;
      const staged = new Map(queue.reports);
      const recovery = await recoverReportJournal(config, state.records);
      for (const row of recovery.reports) {
        if (row.queuedAt && !staged.has(row.retryOf)) staged.set(row.retryOf, row);
      }
      const due = [...staged.values()];
      let replayError: unknown;
      try {
        await retryDeferredUnknownCreateNotices(config);
      } catch (error) {
        if (error instanceof WakeDeadlineExceeded) throw error;
        console.error(`Could not read deferred Dispatch notices: ${error}`);
      }
      if (!reportFilePath(config.report_to)) {
        for (const { failure, previous, retryOf } of queue.savedReplays.values()) {
          try {
            if (
              !(await savedFailurePost(previous.destination, previous.deliveryKey, "comments", {
                followSavedDestination: true,
              }))
            )
              continue;
            await sendWakeReport(state, failure, previous, retryOf);
          } catch (error) {
            if (error instanceof WakeDeadlineExceeded) throw error;
            replayError = preferReportError(replayError, error);
          }
        }
      }
      queue.flushed = true;
      await deliverWakePlan(state, config, queue, healthy, due, replayError);
    },
    `${runReportPath()}.failure-cause-locks/${scope}`,
    30
  );
}

async function deliverWakePlan(
  state: WakeState,
  config: ProxyConfig,
  queue: NonNullable<ReturnType<typeof wakeReportQueue>>,
  healthy: ReadonlySet<string>,
  due: readonly PendingReport[],
  appendError: unknown
): Promise<void> {
  const send = async (report: Notice) => {
    try {
      if (reportFilePath(config.report_to) && !reportFilePath(report.destination)) {
        if (report.fullList) {
          await appendRunReportOnce({
            type: "report_full_list_deferred",
            failure_key: report.key,
            destination: report.destination,
            at: queue.at,
            error: "The current file destination holds the unfinished Dispatch report.",
          });
        }
        return;
      }
      const ownerUnknown = state.records.some(
        (row) => row.delivery_key === report.key && row.state === "unknown"
      );
      await sendWakeReport(
        state,
        report.failure,
        {
          planned: true,
          ownerDelivered: false,
          ownerUnknown,
          destination: report.destination,
          deliveryKey: report.key,
          deliveryBody: report.body,
          fullList: report.fullList,
          locallyRecorded: true,
          pending: ["owner"],
        },
        report.key
      );
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      appendError = preferReportError(appendError, error);
    }
  };
  const plan = await planCauseNotices(
    config,
    due,
    state.records,
    queue.at,
    healthy,
    activeJudgmentFailures(state),
    send
  ).catch((error: unknown) => {
    throw preferReportError(error, appendError);
  });
  for (const { failure, id, cause, notice } of plan.observations) {
    try {
      await state.append({
        type: "report",
        kind: "proxy",
        state: "observed",
        failure_type: failure.type,
        failure_at: failure.at,
        failure_kind: failure.kind,
        failure_item: failure.item,
        failure_session: failure.session,
        failure_key: failure.key,
        message: failure.message,
        report_cause: cause,
        report_notice_key: notice,
        report_occurrence: id,
        report_batch_members: failure.recoveredReport ? [failure.recoveredReport] : undefined,
      });
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      appendError = preferReportError(appendError, error);
      break;
    }
  }
  for (const report of plan.saved) await send(report);
  for (const report of plan.notices) {
    if (reserveWakeReportSlot(config)) await send(report);
  }
  if (appendError) throw appendError;
}

function preferReportError(first: unknown, next: unknown): unknown {
  if (first instanceof ReportLockContention && !(next instanceof ReportLockContention)) {
    return next ?? first;
  }
  return first ?? next;
}
