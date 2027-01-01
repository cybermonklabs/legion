import { existsSync } from "node:fs";
import type {
  ProxyFailure,
  ReportAttempt,
  ReportConfig,
  ReportDelivery,
} from "./failure-report.ts";
import { reportDeliveryScope } from "./failure-report-journal.ts";
import { reportFilePath } from "./report-destination.ts";
import { appendRunReport, readReportRows, withRunReport } from "./run-report-file.ts";

export function writeFailureCheckpoint(
  config: ReportConfig,
  failure: ProxyFailure,
  destination: string | undefined,
  delivery: Pick<ReportDelivery, "key" | "body"> | undefined,
  queuedAt?: string,
  lockWaitSeconds?: number
): Promise<void> {
  return appendRunReport(
    {
      type: "report",
      owner: config.owner.github,
      destination,
      failure,
      ...(delivery && {
        delivery_scope: reportDeliveryScope(config, destination),
        delivery_key: delivery.key,
        delivery_body: delivery.body,
        ...(queuedAt && { delivery_queued_at: queuedAt }),
      }),
    },
    { durable: delivery !== undefined, lockWaitSeconds }
  );
}

export function reportFields(failure: ProxyFailure, attempt: ReportAttempt, retryOf?: string) {
  const recorded = attempt.locallyRecorded || attempt.ownerDelivered;
  return {
    type: "report",
    kind: "proxy",
    state: attempt.ownerDelivered
      ? "reported"
      : attempt.refusalCode
        ? "refused"
        : attempt.ownerUnknown
          ? "unknown"
          : recorded && !(attempt.fullList !== undefined && attempt.pending.length)
            ? "reported"
            : "delivery_failed",
    failure_at: failure.at,
    failure_type: failure.type,
    message: attempt.locallyRecorded && !attempt.pending.length ? undefined : failure.message,
    failure_kind: failure.kind,
    failure_item: failure.item,
    failure_session: failure.session,
    failure_key: recorded ? failure.key : undefined,
    owner_delivered: attempt.ownerDelivered,
    owner_receipt: attempt.ownerReceipt,
    delivery_destination: attempt.destination,
    delivery_key: attempt.deliveryKey,
    delivery_planned: attempt.planned,
    delivery_file_written: Boolean(
      reportFilePath(attempt.destination) && attempt.locallyRecorded && !attempt.pending.length
    ),
    delivery_route: attempt.locallyRecorded ? "local" : undefined,
    destination_refused: attempt.refusedDestination,
    delivery_refusal_code: attempt.refusalCode,
    ask_id: attempt.askId,
    attempted_key: failure.key,
    delivery_errors: attempt.errors,
    delivery_pending: attempt.pending,
    report_retry_of: retryOf,
    report_batch_members: failure.batchMembers,
  };
}

export function hasNamedReport(path: string, key: string): Promise<boolean> {
  if (!existsSync(path)) return Promise.resolve(false);
  return withRunReport(
    true,
    async (file) => {
      const records = await readReportRows(file, "configured report file");
      return records.some((row) => row.notice_key === key);
    },
    path
  );
}

export function writeNamedReport(
  path: string,
  owner: string,
  failure: ProxyFailure,
  key: string | undefined,
  fullList?: string
): Promise<void> {
  return withRunReport(
    true,
    async (file) => {
      const records = await readReportRows(file, "configured report file");
      if (key && records.some((row) => row.notice_key === key)) return;
      await file.writeFile(
        `${JSON.stringify({ type: "report", owner, notice_key: key, failure, full_list: fullList })}\n`
      );
      await file.sync();
    },
    path
  );
}
