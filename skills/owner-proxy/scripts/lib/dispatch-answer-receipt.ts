import { dispatchOrigin } from "./act-request.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { stringField, stringsField } from "./json.ts";
import { isolatedReportOrigin } from "./report-destination.ts";

export function isDispatchEventId(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function issueEventsPath(issue: string) {
  return `/api/v1/issues/${issue}/events`;
}

export function dispatchReceiptOrigin(
  origin = process.env.DISPATCH_PUBLIC_URL
): string | undefined {
  const isolated = isolatedReportOrigin();
  if (isolated) return isolated;
  if (!origin) return;
  try {
    const publicOrigin = dispatchOrigin(origin);
    const url = new URL(publicOrigin);
    const host = url.hostname.replace(/\.$/, "");
    if (
      url.protocol === "https:" &&
      !/^(?:localhost$|127\.|\[::1\]$)/.test(host) &&
      !/\.(?:localhost|local|svc)$/.test(host)
    )
      return publicOrigin;
  } catch {
    return;
  }
}

export function dispatchEventLink(path: string, origin?: string): string | undefined {
  const linkOrigin = dispatchReceiptOrigin(origin);
  if (linkOrigin) return new URL(path, linkOrigin).href;
}

const artifactIdPattern = "[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}";
const artifactId = new RegExp(`^${artifactIdPattern}$`);
function dispatchAnswerEventPath(
  item: string,
  kind: unknown,
  eventId: unknown
): string | undefined {
  if (!isDispatchEventId(eventId) || (kind !== "questions" && kind !== "approvals")) return;
  try {
    const { issue, project, artifact } = dispatchAskTarget(item);
    if (issue) return `${issueEventsPath(issue)}?ids=${eventId}`;
    if (artifact && artifactId.test(artifact))
      return `/api/v1/artifacts/${artifact}/events?ids=${eventId}`;
    const query = new URLSearchParams({
      assignee: "me",
      kind: kind === "questions" ? "ask" : "approval",
      project,
    });
    return `/api/v2/events/${eventId}?${query}`;
  } catch {
    return;
  }
}

export function dispatchAnswerEventLink(
  item: string,
  kind: unknown,
  eventId: unknown,
  origin?: string
): string | undefined {
  const path = dispatchAnswerEventPath(item, kind, eventId);
  if (path) return dispatchEventLink(path, origin);
}

export function dispatchAnswerDecision(answer: unknown): string | undefined {
  const text = stringField(answer, "text")
    .replace(/\r\n?/g, "\n")
    .trim()
    .replace(
      /(?:^|\n\n)(?:Owner proxy act [^\n]+ \(judge [^\n]+\)\.|<!-- owner-proxy-repair:[\w-]+ -->)$/,
      ""
    )
    .replace(/(?:^|\n\n)The owner's proxy wrote this\.$/, "")
    .trim();
  return [...stringsField(answer, "selected"), text].filter(Boolean).join(", ") || undefined;
}
