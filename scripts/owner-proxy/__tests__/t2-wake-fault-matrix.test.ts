import { expect, test } from "bun:test";
import {
  createDispatchKindSources,
  dispatchReplaySource,
  readDispatchEventHead,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { assertCreateFault, type MatrixFault as Fault } from "./fixtures/t2-create-matrix.ts";
import { type MatrixResponse, matrixServer, readMatrixJSON } from "./fixtures/t2-matrix-http.ts";

const at = "2026-12-30T09:00:00.000Z";
const next = "2026-12-30T09:05:00.000Z";
const deadlineMs = 240_000;
const first = "da5d83c6-9b21-4bde-9429-1d4c9310d66a";
const second = "6fbb626c-76ed-41fb-910f-7f6101deb014";
const closed = "2eb94cf0-6679-4cae-8a75-d8e9416c1626";
const artifact = "2fb238d2-41c1-4bdb-ad0c-c44cbc8e1624";
const approvalDocument = {
  artifact_id: artifact,
  name: "spec.md",
  version: 2,
  requested_version: 2,
};
const owner = { email: "owner@example.org", github: "owner" };
const ref = (id: string) => `dispatch://PROBE-1/ask/${id}`;
const scope: SourceScope = {
  config: { owner } as SourceScope["config"],
  projects: ["PROBE"],
  excludeProjects: ["OTHER"],
};

const faultNames = ["503", "malformed", "lost response", "at deadline"] as const;
type InboxOperation = "waiting" | "full" | "gap";
type Operation = InboxOperation | "event index" | "event detail";
type WireKind = "approval" | "question";
const discovery = {
  waiting: "waiting_read",
  full: "reconcile",
  gap: "gap",
  "event index": "event",
  "event detail": "event",
} as const;

function fullAsk(id: string, kind: WireKind) {
  return {
    id,
    kind,
    project: "PROBE",
    issue_key: "PROBE-1",
    artifact_id: artifact,
    created_at: at,
    edited_at: at,
    revision: 2,
    state: "open",
    waiting_on: "human",
    question: "Fixture ask",
    ...(kind === "approval" && {
      approval: { ...approvalDocument, documents: [approvalDocument] },
    }),
  };
}

function inboxPage(items: readonly unknown[]) {
  return { items, total: items.length, limit: 200, offset: 0 };
}

function eventRow(id: number, kind: WireKind, project = "PROBE") {
  return {
    id,
    project,
    type: id === 1011 ? "ask.answered" : "ask.opened",
    created_at: at,
    payload: { kind },
  };
}

function eventPage(items: readonly unknown[], next: string | null = null) {
  return { items, next };
}

function eventDetail(id: number, kind: WireKind) {
  const item = id === 11 ? first : id === 12 ? second : closed;
  return {
    ...eventRow(id, kind),
    ...(id === 1011 && { actor: { kind: "user", id: owner.email } }),
    payload: {
      ...fullAsk(item, kind),
      ...(id === 1011 && {
        state: "answered",
        answer: { user: owner.email, at, text: "Owner answered", selected: ["Approve"] },
      }),
    },
  };
}

function hasQuery(url: URL, fields: Record<string, string>) {
  const expected = new URLSearchParams(fields);
  expected.sort();
  url.searchParams.sort();
  return url.searchParams.toString() === expected.toString();
}

function faultResponse(fault: Fault, body: unknown): MatrixResponse | null {
  if (fault === "503") return { status: 503, body: "Fixture rejected the read" };
  if (fault === "lost response") return null;
  return { body };
}

async function assertSourceFault(operation: Operation, kind: WireKind, fault: Fault) {
  const inboxPath = `/api/v2/asks?state=open&waiting_on=me&kind=${kind}&limit=200&project=PROBE`;
  const isEvent = operation === "event index" || operation === "event detail";
  const otherKind = kind === "approval" ? "question" : "approval";
  const detailQuery = {
    assignee: "me",
    kind: kind === "approval" ? "approval" : "ask",
    project: "PROBE",
    exclude_project: "OTHER",
  };
  const index = [
    eventRow(11, kind),
    eventRow(12, kind),
    eventRow(13, kind, "OTHER"),
    ...Array.from({ length: 997 }, (_, n) => eventRow(14 + n, otherKind)),
    eventRow(1011, kind),
  ];
  const records: WakeEntry[] = [
    { id: "start", kind: "proxy", type: "start", at, event_cursor: 10 },
    ...(operation === "full" ? [] : [{ id: "wake", kind: "proxy", type: "wake", at, full: true }]),
  ];
  const lateOperations: string[] = [];
  const unexpected: string[] = [];
  const inFlight = new Set<Promise<unknown>>();
  const faultHits: string[] = [];
  let traces = { inbox: [] as InboxOperation[], index: [] as number[], detail: [] as number[] };
  let elapsed = 0;
  let recovering = false;
  let cutRead: string | undefined;
  let offeredGap = false;
  let inboxOperation: InboxOperation | undefined;
  const server = await matrixServer((request) => {
    const path = request.url ?? "";
    const url = new URL(path, "http://127.0.0.1");
    const reject = () => {
      unexpected.push(`${request.method} ${path}`);
      return { status: 400, body: "Unexpected matrix request" };
    };
    const reply = (route: Operation, body: unknown, malformed: unknown) => {
      if (recovering || route !== operation) return { body };
      faultHits.push(route);
      if (fault === "at deadline" && route !== "gap") cutRead = path;
      return faultResponse(fault, fault === "malformed" ? malformed : body);
    };
    if (request.method !== "GET") return reject();
    if (path === inboxPath) {
      const route = inboxOperation;
      inboxOperation = undefined;
      if (
        !route ||
        (route === "gap" && (operation !== "gap" || !offeredGap || traces.inbox.includes("gap")))
      ) {
        return reject();
      }
      traces.inbox.push(route);
      if (route !== operation || (recovering && route === "gap" && fault === "at deadline")) {
        return { body: inboxPage([]) };
      }
      const rows = [first, second].map((id) => ({ ...fullAsk(id, kind), last_reply: null }));
      if (recovering && fault === "malformed") return { body: inboxPage(rows.slice(0, 1)) };
      return reply(route, inboxPage(rows), inboxPage([{ ...rows[0], created_at: null }, rows[1]]));
    }
    if (url.pathname === "/api/v2/events") {
      const after = url.searchParams.get("after");
      if (!after || path !== `/api/v2/events?after=${after}&limit=1000`) return reject();
      const cursor = Number(after);
      traces.index.push(cursor);
      if (operation === "gap") {
        const marker = recovering ? 14 : 12;
        offeredGap = cursor < marker;
        return { body: eventPage(offeredGap ? [eventRow(marker, otherKind)] : []) };
      }
      if (!isEvent) return { body: eventPage([]) };
      const rows = index.filter(({ id }) => id > cursor).slice(0, 1000);
      if (cursor !== 10) return { body: eventPage(rows) };
      const nextPage = "/api/v2/events?after=1010&limit=1000";
      return reply(
        "event index",
        eventPage(rows, nextPage),
        eventPage([{ ...rows[0], type: null }, ...rows.slice(1)], nextPage)
      );
    }
    const event = /^\/api\/v2\/events\/(11|12|1011)$/.exec(url.pathname);
    if (!isEvent || !event || !hasQuery(url, detailQuery)) return reject();
    const id = Number(event[1]);
    traces.detail.push(id);
    const detail = eventDetail(id, kind);
    return id === 11
      ? reply("event detail", detail, { ...detail, payload: null })
      : { body: detail };
  });
  const read: DispatchRead = async (_config, path) => {
    if (elapsed >= deadlineMs) lateOperations.push(path);
    const response = readMatrixJSON(server.origin + path);
    inFlight.add(response);
    try {
      const result = await response;
      if (path === cutRead) elapsed = deadlineMs;
      return result;
    } finally {
      inFlight.delete(response);
    }
  };
  const source = createDispatchKindSources(read)[kind === "approval" ? 0 : 1];
  function execute() {
    const now = recovering ? next : at;
    let waitingReads = 0;
    const runtime: WakeRuntime = {
      monotonicNow: () => elapsed,
      deadlineMs,
      now: new Date(now),
      records: [...records],
      sources: [
        {
          kind: source.kind,
          mode: () => "shadow",
          waiting: () => {
            inboxOperation = waitingReads++ === 0 ? "waiting" : "gap";
            return source.readWaiting(scope);
          },
          full: () => {
            inboxOperation = "full";
            return source.readFull(scope);
          },
          fromEvent: (row) => source.fromEvents?.(row, scope) ?? Promise.resolve(null),
        },
      ],
      alwaysAsk: [],
      dispatch: {
        ...dispatchReplaySource(scope.config),
        head: () => readDispatchEventHead(scope.config, read),
        events: (cursor) => readDispatchEventIndex(scope.config, cursor, read),
      },
      append: async (fields) => {
        if (elapsed >= deadlineMs) lateOperations.push(fields.type);
        const record = { ...fields, id: `record-${records.length}`, at: now };
        records.push(record);
        if (
          !recovering &&
          operation === "gap" &&
          fault === "at deadline" &&
          fields.type === "source_read"
        ) {
          elapsed = deadlineMs;
        }
        return record;
      },
      report: async (failure) => {
        if (elapsed >= deadlineMs) lateOperations.push(failure.type);
        return { ownerDelivered: true, pending: [], errors: [] };
      },
    };
    return runWake(runtime);
  }

  const expectedInbox: InboxOperation[] =
    operation === "gap"
      ? ["waiting", "gap"]
      : operation === "full"
        ? ["waiting", "full"]
        : ["waiting"];
  const partialEvent =
    (operation === "event detail" && fault !== "at deadline") ||
    (operation === "event index" && fault === "malformed");
  const intact = fault === "malformed" || partialEvent;
  const firstDetails: number[] = [];
  if (operation === "event detail") firstDetails.push(11, 12);
  if (operation === "event index" && partialEvent) firstDetails.push(12);
  if (partialEvent) firstDetails.push(1011);
  try {
    const firstWake = await execute();
    await Promise.allSettled(inFlight);
    expect(unexpected).toEqual([]);
    expect(faultHits).toEqual([operation]);
    expect(traces.inbox).toEqual(expectedInbox);
    expect(traces.index).toEqual(partialEvent ? [10, 1010] : [10]);
    expect(traces.detail.sort((a, b) => a - b)).toEqual(firstDetails);
    expect(firstWake.cursor).toBe(operation === "gap" ? 12 : 10);
    if (fault === "at deadline") {
      expect(firstWake).toMatchObject({
        deadline_exceeded: true,
        wake: null,
        work: [],
        reports: [],
      });
      expect(lateOperations).toEqual([]);
      if (operation === "gap") {
        expect(records.filter(({ type }) => type === "found")).toEqual([]);
        expect(records).toContainEqual(
          expect.objectContaining({
            type: "source_read",
            observations: expect.objectContaining({
              path: "gap",
              items: [first, second].map((id) => expect.objectContaining({ item: ref(id) })),
            }),
          })
        );
      }
    } else {
      expect(firstWake.work.map(({ item }) => item)).toEqual(intact ? [ref(second)] : []);
      const cause =
        fault === "503"
          ? /HTTP 503/
          : fault === "lost response"
            ? /socket hang up|ECONNRESET/i
            : /ask arrival|no valid type|invalid detail/;
      const failures = firstWake.reports.filter(({ type }) => type === "source_unreadable");
      expect(failures).toHaveLength(1);
      expect(failures[0]?.message).toMatch(cause);
      const failedRead = partialEvent
        ? "Dispatch event 11"
        : operation === "event index"
          ? "Dispatch event log after 10"
          : `${source.kind} ${discovery[operation]} read`;
      expect(failures[0]?.message).toContain(failedRead);
      if (operation === "gap") {
        expect(firstWake.sources[source.kind]).toMatchObject({
          waiting_read: { ok: true, count: 0, emptyConfirmed: true },
          gap_read: { ok: false, count: intact ? 1 : 0 },
        });
      }
      if (operation === "waiting" || operation === "full") {
        const status = firstWake.sources[source.kind];
        expect(operation === "full" ? status?.reconcile : status).toMatchObject({
          ok: false,
          count: intact ? 1 : 0,
        });
      }
      if (operation === "full")
        expect(records.at(-1)).toMatchObject({ full: false, full_sources: [] });
    }
    expect(
      records.filter(({ type }) => type === "event_wait").map(({ event_id }) => event_id)
    ).toEqual(partialEvent ? [11] : []);
    expect(
      records.filter(({ type }) => type === "handled").map(({ event_id }) => event_id)
    ).toEqual(partialEvent ? [12, 1011] : []);
    if (partialEvent) {
      expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
        cursor: 10,
        scan_after: 1011,
        pending_events: [11],
      });
    }

    recovering = true;
    elapsed = 0;
    cutRead = undefined;
    offeredGap = false;
    traces = { inbox: [], index: [], detail: [] };
    const recovered = await execute();
    expect(recovered.deadline_exceeded).toBeUndefined();
    expect(unexpected).toEqual([]);
    expect(server.errors).toEqual([]);
    expect(faultHits).toEqual([operation]);
    expect(traces.inbox).toEqual(expectedInbox);
    if (partialEvent) {
      expect(traces.index.sort((a, b) => a - b)).toEqual([10, 1011]);
    } else {
      expect(traces.index).toEqual(isEvent ? [10, 1010] : operation === "gap" ? [12] : [10]);
    }
    expect(traces.detail.sort((a, b) => a - b)).toEqual(
      isEvent ? (partialEvent ? [11] : [11, 12, 1011]) : []
    );
    expect(recovered.cursor).toBe(isEvent ? 1011 : operation === "gap" ? 14 : 10);
    expect(recovered.work.map(({ item }) => item).sort()).toEqual([ref(first), ref(second)].sort());
    const revision =
      kind === "approval" ? { documents: [{ artifact_id: artifact, version: 2 }] } : at;
    const found = records
      .filter(({ type }) => type === "found")
      .sort((a, b) => String(a.item).localeCompare(String(b.item)));
    expect(found).toHaveLength(2);
    expect(found).toMatchObject(
      [second, first].map((id) => ({
        item: ref(id),
        revision,
        project: "PROBE",
        found_by: discovery[operation],
      }))
    );
    const status = recovered.sources[source.kind];
    if (operation === "gap")
      expect(status).toMatchObject({
        waiting_read: { ok: true, count: 0, emptyConfirmed: true },
        gap_read: { ok: true, count: fault === "at deadline" ? 0 : intact ? 1 : 2 },
      });
    if (operation === "full") {
      expect(status?.reconcile).toMatchObject({ ok: true, count: intact ? 1 : 2 });
      expect(records.at(-1)).toMatchObject({ full: true, full_sources: [source.kind] });
    }
    if (operation === "waiting") expect(status).toMatchObject({ ok: true, count: intact ? 1 : 2 });
    if (isEvent) {
      const handled = records
        .filter(({ type }) => type === "handled")
        .map(({ event_id }) => event_id);
      expect(handled).toEqual(partialEvent ? [12, 1011, 11] : [11, 12, 1011]);
      const cursor = records.findLast(({ type }) => type === "cursor");
      expect(cursor).toMatchObject({ cursor: 1011 });
      expect(cursor?.pending_events).toBeUndefined();
      expect(records.filter(({ type }) => type === "owner_answer")).toMatchObject([
        {
          event_id: 1011,
          item: ref(closed),
          owner_answer: { user: owner.email, text: "Owner answered" },
        },
      ]);
    }
  } finally {
    await server.stop();
  }
}

const sourceCases = (["approval", "question"] as const).flatMap((kind) =>
  (["waiting", "full", "gap", "event index", "event detail"] as const).map((operation) => ({
    name: `${kind} ${operation}`,
    run: (fault: Fault) => assertSourceFault(operation, kind, fault),
  }))
);

const createCases = (["failure comment", "project ledger document"] as const).map((operation) => ({
  name: operation,
  run: (fault: Fault) => assertCreateFault(operation, fault),
}));
test.each(
  sourceCases.flatMap(({ name, run }) => faultNames.map((fault) => ({ name, fault, run })))
)("$name after $fault", ({ run, fault }) => run(fault));

test.each(
  createCases.flatMap(({ name, run }) => faultNames.map((fault) => ({ name, fault, run })))
)("$name after $fault", ({ run, fault }) => run(fault));
