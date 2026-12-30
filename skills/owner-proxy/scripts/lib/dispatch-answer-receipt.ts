import { dispatchOrigin } from "./act-request.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { stringField, stringsField } from "./json.ts";

export function isDispatchEventId(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

export function dispatchAnswerEventLink(
  item: string,
  kind: unknown,
  eventId: unknown,
  origin?: string
): string | undefined {
  if (!isDispatchEventId(eventId) || (kind !== "questions" && kind !== "approvals")) return;
  try {
    const { issue, project } = dispatchAskTarget(item);
    const query = new URLSearchParams({
      assignee: "me",
      kind: kind === "questions" ? "ask" : "approval",
      project,
    });
    const path = issue
      ? `/api/v1/issues/${issue}/events?ids=${eventId}`
      : `/api/v2/events/${eventId}?${query}`;
    return new URL(path, dispatchOrigin(origin)).href;
  } catch {
    return;
  }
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
