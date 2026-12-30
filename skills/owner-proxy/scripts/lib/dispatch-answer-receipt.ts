import { dispatchOrigin } from "./act-request.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { asObject, stringField, stringsField } from "./json.ts";
import { isolatedReportOrigin } from "./report-destination.ts";

export function isDispatchEventId(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function issueEventsPath(issue: string) {
  return `/api/v1/issues/${issue}/events`;
}

export function dispatchEventLink(item: string, path: string, origin?: string): string | undefined {
  const publicOrigin = process.env.DISPATCH_PUBLIC_URL || undefined;
  const linkOrigin = origin ?? isolatedReportOrigin() ?? publicOrigin;
  if (!linkOrigin) return item;
  try {
    return new URL(path, dispatchOrigin(linkOrigin)).href;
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
  if (!isDispatchEventId(eventId) || (kind !== "questions" && kind !== "approvals")) return;
  try {
    const { issue, project } = dispatchAskTarget(item);
    const query = new URLSearchParams({
      assignee: "me",
      kind: kind === "questions" ? "ask" : "approval",
      project,
    });
    const path = issue
      ? `${issueEventsPath(issue)}?ids=${eventId}`
      : `/api/v2/events/${eventId}?${query}`;
    return dispatchEventLink(item, path, origin);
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

export async function findDispatchAnswerEvent(
  eventsPath: string,
  read: (path: string) => Promise<unknown>,
  matches: (event: Record<string, unknown>) => boolean,
  lowerId: number | undefined
): Promise<number | undefined> {
  const limit = 200;
  const query = new URLSearchParams({ order: "desc", limit: String(limit) });
  let prior = Number.POSITIVE_INFINITY;
  for (;;) {
    const rows = await read(`${eventsPath}?${query}`);
    if (!Array.isArray(rows) || rows.length > limit) {
      throw new Error("Dispatch did not return an answer event page");
    }
    const ids: number[] = [];
    let atLowerId = false;
    for (const raw of rows) {
      const event = asObject(raw);
      if (!isDispatchEventId(event?.seq) || event.seq >= prior || !isDispatchEventId(event.id)) {
        throw new Error("Dispatch returned an invalid answer event position");
      }
      prior = event.seq;
      if (lowerId !== undefined && event.id <= lowerId) atLowerId = true;
      else if (event.type === "ask.answered" && matches(event)) {
        ids.push(event.id);
      }
    }
    if (ids.length > 0 || rows.length < limit || atLowerId) {
      return ids.length === 1 ? ids[0] : undefined;
    }
    query.set("before", String(prior));
  }
}
