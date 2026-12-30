import { dispatchCreateKey } from "./commands.ts";
import { normalizeDispatchCommentBody } from "./failure-delivery.ts";
import type {
  ProxyFailure,
  ReportConfig,
  ReportDelivery,
  ReportProgress,
} from "./failure-report.ts";

export function planDelivery(
  config: ReportConfig,
  failure: ProxyFailure,
  issue: string | undefined,
  previous: ReportProgress | undefined
): ReportDelivery | undefined {
  if (
    !issue ||
    (previous &&
      (previous.ownerDelivered || previous.refusalCode || !previous.pending.includes("owner")))
  ) {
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
      normalizeDispatchCommentBody(
        `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`
      ),
    ...(notice && { notice }),
  };
}
