import { dispatchCreateKey } from "./commands.ts";
import { normalizeDispatchCommentBody } from "./failure-delivery.ts";
import type {
  ProxyFailure,
  ReportConfig,
  ReportDelivery,
  ReportProgress,
} from "./failure-report.ts";
import { ownerInboxRoute, REPORT_ISSUE } from "./report-destination.ts";

export function reportDeliveryTo(
  destination: string,
  content: { key: string; body: string; notice?: ReportDelivery["notice"] }
): ReportDelivery | undefined {
  const inbox = ownerInboxRoute(destination);
  if (inbox) return { ...content, channel: "ask", ...inbox };
  if (REPORT_ISSUE.test(destination)) return { ...content, channel: "comment", issue: destination };
}

export function planDelivery(
  config: ReportConfig,
  failure: ProxyFailure,
  destination: string,
  previous: ReportProgress | undefined
): ReportDelivery | undefined {
  if (
    destination === "file" ||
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
          destination,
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
  return reportDeliveryTo(destination, {
    key,
    body:
      previous?.deliveryBody ??
      normalizeDispatchCommentBody(
        `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`
      ),
    ...(notice && { notice }),
  });
}
