import { GRAPH_ASK_PREFIX, graphAskPath } from "../../lib/ask-marker.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import type { EventIndexRow, Source, SourceEvent, SourceResult, SourceScope } from "../registry.ts";
import { askItem, object, text, timestamp, type WireKind } from "./shape.ts";
import { type DispatchRead, readAsDispatchOwner } from "./transport.ts";

export const EVENT_PAGE_SIZE = 1000;

function eventId(value: unknown, label: string): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new Error(`Dispatch returned an invalid ${label}`);
  }
  return value;
}

export async function readDispatchEventHead(
  config: ProxyConfig,
  read: DispatchRead = readAsDispatchOwner
): Promise<number> {
  const who = object(await read(config, "/auth/whoami"));
  const head = text(who?.event_head);
  if (!head || !/^(?:0|[1-9]\d*)$/.test(head)) {
    throw new Error("Dispatch whoami did not return a decimal event_head string");
  }
  return eventId(Number(head), "event head");
}

export async function readDispatchEventIndex(
  config: ProxyConfig,
  cursor: number,
  read: DispatchRead = readAsDispatchOwner
): Promise<EventIndexRow[]> {
  let prior = eventId(cursor, "event cursor");
  const rows = await read(
    config,
    `/api/v1/events/log?view=ids&after=${prior}&limit=${EVENT_PAGE_SIZE}`
  );
  if (!Array.isArray(rows) || rows.length > EVENT_PAGE_SIZE) {
    throw new Error("Dispatch event log did not return a page of IDs");
  }
  return rows.map((value) => {
    const row = object(value);
    const id = eventId(row?.id, "event ID");
    const type = text(row?.type);
    if (!type || id <= prior) throw new Error("Dispatch event IDs are invalid or out of order");
    prior = id;
    const kind = text(row?.kind);
    const project = text(row?.project);
    return { id, type, ...(kind && { kind }), ...(project && { project }) };
  });
}

function queryOf(scope: SourceScope, kind: WireKind, inbox: boolean): URLSearchParams {
  const query = new URLSearchParams({ assignee: "me", kind: kind === "question" ? "ask" : kind });
  if (inbox) query.set("waiting_on", "human");
  for (const project of scope.projects ?? []) query.append("project", project);
  for (const project of scope.excludeProjects ?? []) query.append("exclude_project", project);
  if (kind === "question") query.set("exclude_question_prefix", GRAPH_ASK_PREFIX);
  return query;
}

// The graph_items kind owns the asks it makes. The Inbox query asks Dispatch to leave
// them out; the source drops any that a server without that filter still returns.
function isGraphAsk(row: unknown, kind: WireKind): boolean {
  const question = object(row)?.question;
  return kind === "question" && typeof question === "string" && graphAskPath(question) !== null;
}

function inScope(scope: SourceScope, project: string): boolean {
  return (scope.projects?.includes(project) ?? true) && !scope.excludeProjects?.includes(project);
}

async function readInbox(
  read: DispatchRead,
  scope: SourceScope,
  kind: WireKind,
  keysOnly: boolean
): Promise<SourceResult> {
  if (scope.projects?.length === 0) return { ok: true, count: 0, items: [] };
  const query = queryOf(scope, kind, true);
  if (keysOnly) query.set("view", "keys");
  query.set("confirm_empty", "true");
  try {
    const rows = await read(scope.config, `/api/v1/inbox?${query}`);
    if (object(rows)?.status === "none_waiting")
      return { ok: true, count: 0, items: [], emptyConfirmed: true };
    if (!Array.isArray(rows)) throw new Error("Dispatch Inbox did not return a list");
    const items = rows
      .filter((row) => !isGraphAsk(row, kind))
      .map((row) => {
        const item = askItem(row, kind);
        if (!inScope(scope, item.project)) {
          throw new Error("Dispatch Inbox returned an item outside the project scope");
        }
        return item;
      });
    return { ok: true, count: items.length, items };
  } catch (error) {
    return { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
}

async function readEvent(
  read: DispatchRead,
  scope: SourceScope,
  kind: WireKind,
  event: EventIndexRow
): Promise<SourceEvent | null> {
  if (
    scope.projects?.length === 0 ||
    event.kind !== kind ||
    (event.project && !inScope(scope, event.project))
  ) {
    return null;
  }
  const id = eventId(event.id, "event ID");
  const value = await read(scope.config, `/api/v2/events/${id}?${queryOf(scope, kind, false)}`);
  if (value === undefined) return null;
  const detail = object(value);
  const ask = object(detail?.payload);
  const project = text(detail?.project);
  if (
    !detail ||
    !ask ||
    detail.id !== event.id ||
    detail.type !== event.type ||
    !project ||
    (event.project && project !== event.project) ||
    !inScope(scope, project)
  ) {
    throw new Error(`Dispatch returned invalid detail for event ${event.id}`);
  }

  let state: SourceEvent["state"];
  switch (ask.state) {
    case "open":
      state = ask.waiting_on === "agent" ? "agent" : "waiting";
      break;
    case "answered":
    case "resolved":
      state = "closed";
      break;
    default:
      throw new Error(`Dispatch returned an invalid ask state for event ${event.id}`);
  }
  if (isGraphAsk(ask, kind)) return null;
  const item = askItem(
    {
      ...ask,
      project,
      issue_key: ask.issue_key ?? detail.issue_key,
      artifact_id: ask.artifact_id ?? detail.artifact_id,
    },
    kind
  );
  const result: SourceEvent = {
    id: event.id,
    at: timestamp(detail.created_at, "event time"),
    item,
    state,
  };
  const actor = object(detail.actor);
  const answer = object(ask.answer);
  const author = text(answer?.user)?.toLowerCase();
  if (
    detail.type === "ask.answered" &&
    state === "closed" &&
    ask.state === "answered" &&
    ask.restored !== true &&
    actor?.kind === "user" &&
    author &&
    author === text(actor.id)?.toLowerCase() &&
    answer
  ) {
    const at = timestamp(answer.at, "answer time");
    const selected =
      Array.isArray(answer.selected) && answer.selected.length === 1
        ? answer.selected[0]
        : undefined;
    const outcome =
      kind === "question"
        ? "answered"
        : selected === "Approve"
          ? "approved"
          : selected === "Request changes"
            ? "changes_requested"
            : undefined;
    if (outcome) result.answer = { at, receipt: `/api/v2/events/${id}`, outcome };
    if (outcome && author === scope.config.owner.email.toLowerCase() && !actor.act && !answer.act)
      result.ownerAnswer = answer;
    if (result.ownerAnswer && object(ask.previous_answer))
      result.previousAnswer = ask.previous_answer;
  }
  return result;
}

function source(kind: Source["kind"], wireKind: WireKind, read: DispatchRead): Source {
  return {
    kind,
    readWaiting: (scope) => readInbox(read, scope, wireKind, true),
    readFull: (scope) => readInbox(read, scope, wireKind, false),
    fromEvents: (event, scope) => readEvent(read, scope, wireKind, event),
  };
}

export function createDispatchKindSources(read: DispatchRead): readonly [Source, Source] {
  return [source("approvals", "approval", read), source("questions", "question", read)];
}

export const dispatchKindSources = createDispatchKindSources(readAsDispatchOwner);
