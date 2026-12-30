import { isIP } from "node:net";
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
    const address = host.startsWith("[") ? host.slice(1, -1) : host;
    const labels = host.split(".");
    if (
      url.protocol === "https:" &&
      isIP(address) === 0 &&
      host.length <= 253 &&
      labels.length > 1 &&
      labels.every((label) => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label)) &&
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
const artifactEventPath = new RegExp(`^/api/v1/artifacts/(${artifactIdPattern})/events$`);

function storedArtifactId(links: readonly unknown[], eventId: number) {
  for (const link of links) {
    if (typeof link !== "string") continue;
    const url = URL.parse(link, "https://dispatch.invalid");
    if (url?.search !== `?ids=${eventId}`) continue;
    const id = artifactEventPath.exec(url.pathname)?.[1];
    if (id) return id;
  }
}

function dispatchAnswerEventPath(
  item: string,
  kind: unknown,
  eventId: unknown,
  storedLinks: readonly unknown[] = []
): string | undefined {
  if (!isDispatchEventId(eventId) || (kind !== "questions" && kind !== "approvals")) return;
  try {
    const { issue, project, artifact } = dispatchAskTarget(item);
    if (issue) return `${issueEventsPath(issue)}?ids=${eventId}`;
    const id =
      artifact && artifactId.test(artifact) ? artifact : storedArtifactId(storedLinks, eventId);
    if (id) return `/api/v1/artifacts/${id}/events?ids=${eventId}`;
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
  origin?: string,
  storedLinks: readonly unknown[] = []
): string | undefined {
  const path = dispatchAnswerEventPath(item, kind, eventId, storedLinks);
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
