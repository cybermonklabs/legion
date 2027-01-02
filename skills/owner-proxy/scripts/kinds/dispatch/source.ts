import type { ProxyConfig } from "../../lib/config.ts";
import { eventListPath, parseDispatchEventPage } from "../../lib/dispatch-events.ts";
import { readDispatchList } from "../../lib/dispatch-list-transport.ts";
import { checkWakeDeadline } from "../../lib/wake-deadline.ts";
import type { EventIndexRow, Source, SourceEvent, SourceScope } from "../registry.ts";
import { readDispatchInbox } from "./inbox-source.ts";
import {
  isAskLifecycleEvent,
  type ShadowDispatchFallback,
  shadowEventDetail,
} from "./shadow-compat.ts";
import {
  askItem,
  inProjectScope,
  object,
  scopedAskQuery,
  text,
  timestamp,
  type WireKind,
} from "./shape.ts";
import { type DispatchRead, readAsDispatchOwner } from "./transport.ts";

export const EVENT_PAGE_SIZE = 1000;

export type DispatchEventIndexRow = EventIndexRow & { decodeError?: string };

function isApprovalRequestEvent(type: unknown): boolean {
  return (
    type === "ask.opened" ||
    type === "ask.handed_back" ||
    type === "ask.edited" ||
    type === "ask.asked_of"
  );
}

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
  checkWakeDeadline();
  const who = object(await read(config, "/auth/whoami"));
  const head = text(who?.event_head);
  if (!head || !/^(?:0|[1-9]\d*)$/.test(head)) {
    throw new Error("Dispatch whoami did not return a decimal event_head string");
  }
  return eventId(Number(head), "event head");
}

function projectEventIndexRow(
  row: Record<string, unknown> | undefined,
  id: number,
  shadow?: { fallback: ShadowDispatchFallback; route: string; sourceObservedAt?: string }
): DispatchEventIndexRow {
  const type = text(row?.type);
  if (type && !isAskLifecycleEvent(type)) return { id, type };
  const wireKind = object(row?.payload)?.kind;
  const kind = wireKind === "question" || wireKind === "approval" ? wireKind : undefined;
  const wireProject = row?.project;
  const project = text(wireProject);
  const eligibility = {
    id,
    type: type ?? "",
    ...(kind && { kind }),
    ...(project && { project }),
  };
  if (!type) return { ...eligibility, decodeError: `Dispatch event ${id} has no valid type` };
  if (!kind || (wireProject !== undefined && wireProject !== "" && !project)) {
    return { ...eligibility, decodeError: `Dispatch event ${id} has invalid scope metadata` };
  }
  if (!shadow || !row) return eligibility;
  const { fallback, route, sourceObservedAt } = shadow;
  return {
    ...eligibility,
    shadowDetail: {
      row,
      pageUrl: fallback.receiptUrl(route),
      ...(sourceObservedAt !== undefined && { sourceObservedAt }),
    },
  };
}

export async function readDispatchEventIndex(
  config: ProxyConfig,
  cursor: number,
  read: DispatchRead = readAsDispatchOwner,
  fallback?: ShadowDispatchFallback
): Promise<DispatchEventIndexRow[]> {
  let prior = eventId(cursor, "event cursor");
  const query = { after: prior, limit: EVENT_PAGE_SIZE };
  const rows: DispatchEventIndexRow[] = [];
  const seen = new Set<string>();
  let next: string | null = eventListPath(query);
  while (next !== null && rows.length < EVENT_PAGE_SIZE) {
    const route: string = next;
    let sourceObservedAt: string | undefined;
    const readWithTime: DispatchRead = (config, path, cut) =>
      read(config, path, cut, (at) => {
        sourceObservedAt = at;
      });
    const { value: page } = await readDispatchList(
      async (path) => {
        const body = fallback
          ? await fallback.request(readWithTime, config, path, [
              "owner",
              "human turn",
              "kind",
              "project",
            ])
          : await read(config, path);
        return { body, headers: new Headers() };
      },
      route,
      {},
      undefined,
      (body) => parseDispatchEventPage(body, route, query, seen)
    );
    const shadow = fallback && { fallback, route, sourceObservedAt };
    for (const value of page.items.slice(0, EVENT_PAGE_SIZE - rows.length)) {
      const row = object(value);
      const id = eventId(row?.id, "event ID");
      if (id <= prior) throw new Error("Dispatch event IDs are invalid or out of order");
      prior = id;
      rows.push(projectEventIndexRow(row, id, shadow));
    }
    seen.add(route);
    next = page.next;
  }
  return rows;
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
    scope.mode?.(event.project) === "off" ||
    (event.project && !inProjectScope(scope, event.project))
  ) {
    return null;
  }
  const id = eventId(event.id, "event ID");
  const fallback = event.shadowDetail && scope.dispatchFallback;
  let sourceObservedAt = fallback ? event.shadowDetail?.sourceObservedAt : undefined;
  checkWakeDeadline();
  const shadow = fallback && (await shadowEventDetail(read, fallback, scope, event, kind));
  const value = fallback
    ? shadow?.row
    : await read(
        scope.config,
        `/api/v2/events/${id}?${scopedAskQuery(scope, kind)}`,
        undefined,
        (at) => {
          sourceObservedAt = at;
        }
      );
  checkWakeDeadline();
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
    !inProjectScope(scope, project)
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
  const item = askItem(
    {
      ...ask,
      project,
      issue_key: ask.issue_key ?? detail.issue_key,
      artifact_id: ask.artifact_id ?? detail.artifact_id,
    },
    kind
  );
  if (sourceObservedAt !== undefined) item.source_observed_at = sourceObservedAt;
  if (kind === "question" && (await scope.claimedGraphAsks?.())?.has(text(ask.id) ?? ""))
    return null;
  const at = timestamp(detail.created_at, "event time");
  if (kind === "approval" && isApprovalRequestEvent(detail.type)) {
    item.revision_arrived = at;
    if (typeof detail.seq === "number" && Number.isSafeInteger(detail.seq) && detail.seq > 0)
      item.request_seq = detail.seq;
  }
  const result: SourceEvent = {
    id: event.id,
    at,
    item,
    state,
    ...(state === "closed" && shadow && { closureRead: shadow.receipt }),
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
    const receipt = result.closureRead?.event_url ?? `/api/v2/events/${id}`;
    if (outcome) result.answer = { at, receipt, outcome };
    if (outcome && author === scope.config.owner.email.toLowerCase() && !actor.act && !answer.act)
      result.ownerAnswer = answer;
    if (result.ownerAnswer && object(ask.previous_answer))
      result.previousAnswer = ask.previous_answer;
  }
  return result;
}

function source(kind: Source["kind"], wireKind: WireKind, read: DispatchRead): Source {
  const readInbox = (scope: SourceScope) => readDispatchInbox(read, scope, wireKind);
  return {
    kind,
    readWaiting: readInbox,
    readFull: readInbox,
    fromEvents: (event, scope) => readEvent(read, scope, wireKind, event),
  };
}

export function createDispatchKindSources(read: DispatchRead): readonly [Source, Source] {
  return [source("approvals", "approval", read), source("questions", "question", read)];
}

export const dispatchKindSources = createDispatchKindSources(readAsDispatchOwner);

export function dispatchReplaySource(config: ProxyConfig, fallback?: ShadowDispatchFallback) {
  return {
    pageSize: EVENT_PAGE_SIZE,
    prefetch: !fallback,
    head: () => readDispatchEventHead(config),
    events: (cursor: number) => readDispatchEventIndex(config, cursor, undefined, fallback),
  };
}
