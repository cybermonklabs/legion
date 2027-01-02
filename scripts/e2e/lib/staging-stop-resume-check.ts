export interface StagingSubject {
  store: string;
  project: string;
  issue: string;
  user: string;
  baselineSequence: number;
  startedAt: string;
  endedAt: string;
}

export interface DispatchEvent {
  id: number;
  issue_key: string;
  project: string;
  seq: number;
  type: string;
  actor: { kind: string; id: string; proven?: boolean; act?: unknown };
  created_at: string;
  payload: {
    changed?: string[];
    key?: string;
    eligible?: boolean;
    unmet_blockers?: string[];
    status?: string;
    id?: string;
    kind?: string;
    answer?: { id: string; user: string; selected: string[] };
  };
}

export interface DispatchEventPage {
  store: string;
  request: { method: string; path: string; query: { after: number; limit: number } };
  response: { status: number; body: { items: DispatchEvent[]; total: number } };
}

export function requireObservation(condition: unknown, detail: string): asserts condition {
  if (!condition) throw new Error(detail);
}

export function timestamp(value: string) {
  const match =
    typeof value === "string" &&
    /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d{1,9})?(Z|[+-]\d\d:\d\d)$/.exec(value);
  return match ? Date.parse(match[1] + match[3]) + Number(match[2] ?? 0) * 1000 : NaN;
}

export function isStatusChange(event: DispatchEvent) {
  const changed = event.payload?.changed;
  return event.type === "issue.updated" && Array.isArray(changed) && changed.includes("status");
}

export function isDirectUser(event: DispatchEvent, user: string) {
  const { actor } = event;
  return actor?.kind === "user" && actor.id === user && actor.proven === true && actor.act == null;
}

export function readCommittedEvents(subject: StagingSubject, pages: DispatchEventPage[]) {
  const start = timestamp(subject.startedAt);
  const end = timestamp(subject.endedAt);
  requireObservation(
    subject.store && subject.project && subject.issue && subject.user && start < end,
    "The staging subject needs a recorded store, project, issue, user and time window"
  );
  let sequence = subject.baselineSequence;
  requireObservation(Number.isSafeInteger(sequence) && sequence >= 0, "Missing baseline sequence");
  const ids = new Set<number>();
  const records: DispatchEvent[] = [];
  let previousTime = start;
  requireObservation(Array.isArray(pages) && pages.length > 0, "Event pages are missing");
  let more = true;
  for (const page of pages) {
    requireObservation(page?.store === subject.store, "Event page belongs to a different store");
    const { request, response } = page;
    requireObservation(
      request?.method === "GET" &&
        request.path === `/api/v2/issues/${encodeURIComponent(subject.issue)}/events` &&
        request.query &&
        Object.keys(request.query).length === 2,
      "Capture used a different issue event route or query"
    );
    const { after, limit } = request.query;
    requireObservation(
      more && after === sequence && Number.isSafeInteger(limit) && limit > 0 && limit <= 200,
      "Event pages are missing, repeated or out of order"
    );
    requireObservation(
      response?.status === 200 &&
        Array.isArray(response.body?.items) &&
        response.body.items.length <= limit &&
        response.body.items.length >= Math.min(limit, response.body.total),
      "Invalid issue event response"
    );
    more = response.body.items.length === limit;
    for (const event of response.body.items) {
      requireObservation(
        event.project === subject.project && event.issue_key === subject.issue,
        "Original event belongs to a different project or issue"
      );
      requireObservation(event.seq === ++sequence, "Original events are not contiguous");
      requireObservation(
        Number.isSafeInteger(event.id) && event.id > 0 && !ids.has(event.id),
        "Original event ID is missing or repeated"
      );
      ids.add(event.id);
      const time = timestamp(event.created_at);
      requireObservation(
        time >= previousTime && time <= end,
        "Original event is outside the current observation window"
      );
      previousTime = time;
      records.push(event);
    }
  }
  requireObservation(!more, "Event pages are missing the terminal response");
  return records;
}

export function verifyStagingMoves(subject: StagingSubject, pages: DispatchEventPage[]) {
  return stagingMovesFromEvents(subject, readCommittedEvents(subject, pages));
}

export function stagingMovesFromEvents(subject: StagingSubject, events: DispatchEvent[]) {
  let backlog: DispatchEvent | undefined;
  let todo: DispatchEvent | undefined;
  for (const event of events) {
    if (!isStatusChange(event)) {
      continue;
    }
    const status = event.payload.status;
    if (status === "backlog") {
      requireObservation(!backlog, "Repeated Backlog transition");
      backlog = event;
    } else if (backlog && !todo) {
      requireObservation(
        status === "todo",
        "Backlog must continue to the original Todo transition"
      );
      todo = event;
    }
  }
  requireObservation(backlog && todo, "Expected two committed status events for Backlog and Todo");
  for (const [name, event] of [
    ["Backlog", backlog],
    ["Todo", todo],
  ] as const) {
    requireObservation(
      isDirectUser(event, subject.user),
      `${name} must be the enrolled person's proven direct move without an acting session`
    );
  }
  return { backlog: backlog.seq, todo: todo.seq };
}
