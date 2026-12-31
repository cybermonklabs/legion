import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { reportDeliveryScope } from "./failure-report-journal.ts";
import { recoverReportJournal } from "./failure-report-recovery.ts";
import { planCauseNotices } from "./report-cause-journal.ts";
import { REPORT_ISSUE, reportFilePath } from "./report-destination.ts";
import { wakeReportQueue } from "./report-wake-queue.ts";
import { runReportPath, withRunReport } from "./run-report-file.ts";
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
  queue.flushed = true;
  const scope = dispatchCreateKey("failure-cause-scope", reportDeliveryScope(config, ""));
  await withRunReport(
    false,
    () => deliverWakePlan(state, config, queue, healthy),
    `${runReportPath()}.failure-cause-locks/${scope}`,
    30
  );
}

async function deliverWakePlan(
  state: WakeState,
  config: ProxyConfig,
  queue: NonNullable<ReturnType<typeof wakeReportQueue>>,
  healthy: ReadonlySet<string>
): Promise<void> {
  const staged = new Map(queue.reports);
  const recovery = await recoverReportJournal(config, state.records);
  for (const row of recovery.reports) {
    if (row.queuedAt && !staged.has(row.retryOf)) staged.set(row.retryOf, row);
  }
  const plan = await planCauseNotices(
    config,
    [...staged.values()],
    state.records,
    queue.at,
    healthy,
    activeJudgmentFailures(state)
  );
  let appendError: unknown;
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
      appendError = error;
      break;
    }
  }
  for (const report of plan.notices) {
    if (reportFilePath(config.report_to) && !reportFilePath(report.destination)) continue;
    try {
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
          locallyRecorded: true,
          pending: ["owner"],
        },
        report.key
      );
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      appendError ??= error;
    }
  }
  if (appendError) throw appendError;
}
