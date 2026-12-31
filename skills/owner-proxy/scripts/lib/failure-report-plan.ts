import { dispatchCreateKey } from "./commands.ts";
import type {
  ProxyFailure,
  ReportAttempt,
  ReportConfig,
  ReportDelivery,
  ReportProgress,
} from "./failure-report.ts";
import { normalizeLedgerRef } from "./ledger.ts";

export function reportDeliveryScope(config: ReportConfig, issue = config.report_to): string {
  return JSON.stringify([
    config.owner.email.toLowerCase(),
    config.owner.github.toLowerCase(),
    normalizeLedgerRef(config.ledger),
    process.env.DISPATCH_URL ?? "",
    issue,
  ]);
}

export function planDelivery(
  config: ReportConfig,
  failure: ProxyFailure,
  issue: string | undefined,
  previous: ReportProgress | undefined
): ReportDelivery | undefined {
  if (!issue || (previous && (previous.ownerDelivered || !previous.pending.includes("owner")))) {
    return undefined;
  }
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const notice =
    failure.key && ["unknown_write", "stale_caught", "pre_send_failure"].includes(failure.type)
      ? { key: failure.key, at: failure.at }
      : undefined;
  const key =
    previous?.deliveryKey ??
    notice?.key ??
    (failure.batchMembers && failure.key
      ? failure.key
      : dispatchCreateKey(
          "failure-report",
          config.owner.email.toLowerCase(),
          issue,
          failure.key ??
            JSON.stringify([
              failure.type,
              failure.at,
              failure.kind,
              failure.item,
              failure.session,
              failure.message,
            ])
        ));
  return {
    channel: "comment",
    issue,
    key,
    body:
      previous?.deliveryBody ??
      `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`,
    ...(notice && { notice }),
  };
}

export function reportFields(failure: ProxyFailure, attempt: ReportAttempt, retryOf?: string) {
  const recorded = attempt.locallyRecorded || attempt.ownerDelivered;
  return {
    type: "report",
    kind: "proxy",
    state: attempt.receiptUnknown
      ? "unknown"
      : attempt.refusal
        ? "refused"
        : recorded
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
    delivery_route: attempt.locallyRecorded ? "local" : undefined,
    destination_refused: attempt.refusedDestination,
    delivery_omitted: attempt.ownerOmitted,
    ask_id: attempt.askId,
    attempted_key: failure.key,
    delivery_errors: attempt.errors,
    delivery_pending: attempt.pending,
    report_retry_of: retryOf,
    report_batch_members: failure.batchMembers,
  };
}
