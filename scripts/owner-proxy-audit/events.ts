// Dispatch's events log over the window, and each event in it that is a write of the kind.
import { graphAskPath } from "../owner-proxy/graph/ask-marker.ts";
import { asObject, field, stringField } from "../owner-proxy/graph/json.ts";
import { RECORD_PREFIX } from "../owner-proxy/graph/record-doc.ts";
import { type DispatchGet, getOk, Unreadable } from "../owner-proxy/graph/source.ts";
import type { Findings } from "./findings.ts";
import { inside } from "./window.ts";

/** The most events `/api/v1/events/log` answers at once. */
const EVENT_PAGE = 1000;
/**
 * The events log's API says an event can be made up to 249 s before one with a lower id, so the
 * log is read from this long before the window to this long after it.
 */
const LOG_SKEW_MS = 5 * 60_000;

interface LogEvent {
  id: number;
  type: string;
  created_at: string;
  actor: unknown;
  payload: unknown;
  issue_key: unknown;
  project: unknown;
}

async function eventsAfter(get: DispatchGet, after: number, limit: number): Promise<LogEvent[]> {
  const path = `/api/v1/events/log?after=${after}&limit=${limit}`;
  const body = await getOk(get, path);
  if (!Array.isArray(body)) throw new Unreadable(`${path} answered no list of events`);
  return body.map((raw) => {
    const { id, type, created_at } = asObject(raw) ?? {};
    if (
      typeof id !== "number" ||
      typeof type !== "string" ||
      typeof created_at !== "string" ||
      Number.isNaN(Date.parse(created_at))
    ) {
      throw new Unreadable(`${path} answered an event with no id, type or time`);
    }
    return {
      id,
      type,
      created_at,
      actor: field(raw, "actor"),
      payload: field(raw, "payload"),
      issue_key: field(raw, "issue_key"),
      project: field(raw, "project"),
    };
  });
}

/**
 * The `after` from which the log holds the events made from `from` on. The log reads forward by
 * id alone, so that id is found by bisection on `created_at`.
 */
async function windowStart(get: DispatchGet, from: Date): Promise<number> {
  const reached = async (after: number): Promise<boolean> => {
    const [next] = await eventsAfter(get, after, 1);
    return next === undefined || Date.parse(next.created_at) >= from.getTime();
  };
  if (await reached(0)) return 0;
  let low = 0;
  let high = 1;
  while (!(await reached(high))) {
    low = high;
    high *= 2;
  }
  while (high - low > 1) {
    const middle = Math.floor((low + high) / 2);
    if (await reached(middle)) high = middle;
    else low = middle;
  }
  return high;
}

/**
 * The events of the window. The log answers only up to its safe horizon, and names no horizon but
 * where its answer stops, so a short page ends the window only once the newest event it reached is
 * past `until` by the skew: before that, an event of the window may lie above the horizon.
 */
export async function windowEvents(
  get: DispatchGet,
  since: Date,
  until: Date
): Promise<LogEvent[]> {
  const events: LogEvent[] = [];
  let after = await windowStart(get, new Date(since.getTime() - LOG_SKEW_MS));
  let newest: LogEvent | undefined;
  for (;;) {
    const page = await eventsAfter(get, after, EVENT_PAGE);
    for (const event of page) if (inside(event.created_at, since, until)) events.push(event);
    newest = page.at(-1) ?? newest;
    // A log with no event from the window's start on leaves no event to read, which checkEvents
    // reports as unknown.
    if (newest === undefined || Date.parse(newest.created_at) > until.getTime() + LOG_SKEW_MS) {
      return events;
    }
    if (page.length < EVENT_PAGE) {
      throw new Unreadable(
        `the events log stops at its safe horizon, event ${newest.id} made ${newest.created_at}, which is not ${LOG_SKEW_MS / 60_000} minutes past --until ${until.toISOString()}: an event of the window may not be readable yet`
      );
    }
    after = newest.id;
  }
}

/**
 * The kind's daily record documents hold its entries: making or editing one in the records project
 * is no write of the kind. A rename, a removal, or a document of another name or project is.
 */
function editsRecordDocument(event: LogEvent, recordsProject: string): boolean {
  if (event.type !== "artifact.version" && event.type !== "artifact.created") return false;
  if (event.project !== recordsProject) return false;
  const name =
    stringField(event.payload, "name") || stringField(field(event.payload, "artifact"), "name");
  return name.startsWith(RECORD_PREFIX);
}

/**
 * The key an actor is matched by, for the wakes' actors read from wakes.jsonl and each event's
 * actor alike: if the two formats drift, every write of a wake reads as someone else's.
 */
export function actorKey(actor: unknown): string {
  return `${stringField(actor, "kind")} ${stringField(actor, "id")}`;
}

/**
 * Reports each event of the window that the kind wrote in shadow: an ask that carries its marker
 * line, whoever opened it, and any event but an edit of a record document by one of `actors`, the
 * Dispatch actors the wakes wrote as.
 */
export function checkEvents(
  events: readonly LogEvent[],
  actors: ReadonlySet<string>,
  recordsProject: string,
  window: string,
  findings: Findings
): void {
  if (events.length === 0) {
    findings.unknown.push(
      `/api/v1/events/log holds no event ${window}, so a Dispatch write cannot be ruled out`
    );
  }
  for (const event of events) {
    const on = typeof event.issue_key === "string" ? ` on ${event.issue_key}` : "";
    const what = `event ${event.id} ${event.type}${on} at ${event.created_at}`;
    const actor = actorKey(event.actor);
    const question = event.type === "ask.opened" ? field(event.payload, "question") : "";
    const marked =
      typeof question === "string"
        ? question
            .split(/\r?\n/)
            .map((line) => graphAskPath(line))
            .find((path) => path !== null)
        : undefined;
    if (typeof question !== "string") {
      findings.unknown.push(`${what} carries no question, so a marker line cannot be ruled out`);
    } else if (marked !== undefined) {
      const ask = stringField(event.payload, "id", "(no id)");
      findings.faults.push(
        `${what} by ${actor} opens ask ${ask} with the marker line of ${marked}: the kind asked in shadow`
      );
      continue;
    }
    if (actors.has(actor) && !editsRecordDocument(event, recordsProject)) {
      findings.faults.push(`${what} by a wake's Dispatch actor ${actor}`);
    }
  }
  findings.lines.push(`the wakes' Dispatch actors: ${[...actors].join(", ") || "none read"}`);
  findings.lines.push(`Dispatch events read: ${events.length}`);
}
