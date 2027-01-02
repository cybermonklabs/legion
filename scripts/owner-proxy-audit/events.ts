import { graphAskPath } from "../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import {
  type DispatchGet,
  getOk,
  Unreadable,
} from "../../skills/owner-proxy/scripts/lib/commands.ts";
import { asObject, field, stringField } from "../../skills/owner-proxy/scripts/lib/json.ts";
import { RECORD_PREFIX } from "../../skills/owner-proxy/scripts/lib/record-doc.ts";
import type { Findings } from "./findings.ts";
import { inside } from "./window.ts";

const EVENT_PAGE = 1000;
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

async function eventsAfter(
  get: DispatchGet,
  after: number,
  limit: number,
  sort: "id" | "-id" = "id"
): Promise<LogEvent[]> {
  const path = `/api/v2/events?after=${after}&limit=${limit}&sort=${sort}`;
  const body = await getOk(get, path);
  const items = field(body, "items");
  if (items === null && field(body, "total") === null) return [];
  if (!Array.isArray(items) || items.length > limit) {
    throw new Unreadable(`${path} answered no event page of at most ${limit} items`);
  }
  let previousId = after;
  return items.map((raw) => {
    const { id, type, created_at } = asObject(raw) ?? {};
    if (
      typeof id !== "number" ||
      !Number.isSafeInteger(id) ||
      id <= previousId ||
      typeof type !== "string" ||
      typeof created_at !== "string" ||
      Number.isNaN(Date.parse(created_at))
    ) {
      throw new Unreadable(`${path} answered an event with an invalid cursor, type or time`);
    }
    previousId = id;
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

async function windowStart(get: DispatchGet, from: Date): Promise<number> {
  const reached = async (after: number): Promise<boolean> => {
    const [next] = await eventsAfter(get, after, 1);
    return next === undefined || Date.parse(next.created_at) >= from.getTime();
  };
  if (await reached(0)) return 0;
  const [latest] = await eventsAfter(get, 0, 1, "-id");
  if (latest === undefined) throw new Unreadable("the event log lost its latest readable event");
  let low = 0;
  let high = latest.id;
  while (high - low > 1) {
    const middle = low + Math.floor((high - low) / 2);
    if (await reached(middle)) high = middle;
    else low = middle;
  }
  return high;
}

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

function editsRecordDocument(event: LogEvent, recordsProject: string): boolean {
  if (event.type !== "artifact.version" && event.type !== "artifact.created") return false;
  if (event.project !== recordsProject) return false;
  const name =
    stringField(event.payload, "name") || stringField(field(event.payload, "artifact"), "name");
  return name.startsWith(RECORD_PREFIX);
}

export function actorKey(actor: unknown): string {
  return `${stringField(actor, "kind")} ${stringField(actor, "id")}`;
}

export function checkEvents(
  events: readonly LogEvent[],
  actors: ReadonlySet<string>,
  recordsProject: string,
  window: string,
  findings: Findings
): void {
  if (events.length === 0) {
    findings.unknown.push(
      `/api/v2/events holds no event ${window}, so a Dispatch write cannot be ruled out`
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
