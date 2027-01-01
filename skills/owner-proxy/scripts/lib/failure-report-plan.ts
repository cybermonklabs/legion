import { dispatchCreateKey } from "./commands.ts";
import { MAX_REPORT_UNITS } from "./config-values.ts";
import { failureCommentBody, normalizeDispatchCommentBody } from "./failure-delivery.ts";
import type {
  ProxyFailure,
  ReportConfig,
  ReportDelivery,
  ReportProgress,
} from "./failure-report.ts";
import { REPORT_ISSUE } from "./report-destination.ts";

export function reportDeliveryTo(
  destination: string,
  content: { key: string; body: string; notice?: ReportDelivery["notice"] }
): ReportDelivery | undefined {
  if (REPORT_ISSUE.test(destination)) return { ...content, channel: "comment", issue: destination };
}

export function failureReportHeading({ type, at }: Pick<ProxyFailure, "type" | "at">): string {
  return `Owner proxy reported ${type} at ${at}.`;
}

export function planDelivery(
  config: ReportConfig,
  failure: ProxyFailure,
  destination: string,
  previous: ReportProgress | undefined
): ReportDelivery | undefined {
  if (
    !REPORT_ISSUE.test(destination) ||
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
        `${failureReportHeading(failure)}\n\n${failure.message}${location ? `\n\n${location}` : ""}`
      ),
    ...(notice && { notice }),
  });
}

export function replaceFullListLink(
  config: ReportConfig,
  delivery: ReportDelivery,
  previous: string,
  next: string
): string {
  const sections = delivery.body.split("\n\n");
  const link = sections.indexOf(`Full list: ${previous}`);
  if (link < 0) throw new Error("The saved notice does not link its full list");
  sections[link] = `Full list: ${next}`;
  const limit = config.report_notice_units ?? MAX_REPORT_UNITS;
  let body = sections.join("\n\n");
  while (failureCommentBody({ ...delivery, body }).length > limit) {
    if (sections.length === link + 1)
      throw new Error("The replacement notice cannot fit its full-list link");
    sections.pop();
    body = sections.join("\n\n");
  }
  return body;
}
