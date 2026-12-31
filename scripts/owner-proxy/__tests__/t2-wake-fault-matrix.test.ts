import { expect, test } from "bun:test";
import {
  createDispatchKindSources,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { assertCreateFault, type MatrixFault as Fault } from "./fixtures/t2-create-matrix.ts";

const at = "2026-12-30T09:00:00.000Z";
const first = "da5d83c6-9b21-4bde-9429-1d4c9310d66a";
const second = "6fbb626c-76ed-41fb-910f-7f6101deb014";
const artifact = "2fb238d2-41c1-4bdb-ad0c-c44cbc8e1624";
const ref = (id: string) => `dispatch://PROBE-1/ask/${id}`;
const scope: SourceScope = {
  config: { owner: { email: "owner@example.org", github: "owner" } } as SourceScope["config"],
  projects: ["PROBE"],
};

const faultNames = ["503", "malformed", "lost response", "at deadline"] as const;
type Operation = "waiting" | "full" | "gap" | "event index" | "event detail";
type WireKind = "approval" | "question";

function inboxRow(id: string, kind: WireKind) {
  return {
    id,
    kind,
    project: "PROBE",
    issue_key: "PROBE-1",
    artifact_id: artifact,
    created_at: at,
    edited_at: at,
    waiting_on: "human",
    ...(kind === "approval" && {
      approval: {
        artifact_id: artifact,
        version: 2,
        documents: [{ artifact_id: artifact, version: 2 }],
      },
    }),
  };
}

function eventRow(id: number, kind: WireKind) {
  return { id, kind, project: "PROBE", type: "ask.opened" };
}

function eventDetail(id: number, kind: WireKind, item: string) {
  return {
    ...eventRow(id, kind),
    created_at: at,
    payload: { ...inboxRow(item, kind), state: "open" },
  };
}

function fakeRuntime(
  sources: WakeScope[],
  read: DispatchRead,
  reconcile: boolean,
  monotonicNow: () => number
) {
  const records: WakeEntry[] = [
    { id: "start", kind: "proxy", type: "start", at, event_cursor: 10 },
    { id: "cursor", kind: "proxy", type: "cursor", at, cursor: 10, verified: true },
    ...(reconcile ? [] : [{ id: "wake", kind: "proxy", type: "wake", at, full: true }]),
  ];
  const failures: ProxyFailure[] = [];
  const execute = () => {
    const options: WakeRuntime = {
      ...{ monotonicNow, deadlineMs: 240_000 },
      now: new Date(at),
      records: [...records],
      sources,
      alwaysAsk: [],
      dispatch: {
        head: async () => 10,
        events: (cursor) => readDispatchEventIndex(scope.config, cursor, read),
      },
      append: async (fields) => {
        const record = { ...fields, id: `record-${records.length}`, at } as WakeEntry;
        records.push(record);
        return record;
      },
      report: async (failure) => {
        failures.push(failure);
        return { ownerDelivered: true, pending: [], errors: [] };
      },
    };
    return runWake(options);
  };
  return { execute, failures, records };
}

function transportError(fault: Fault) {
  if (fault === "503") throw new Error("HTTP 503 from fixture");
  if (fault === "lost response") throw new Error("Connection reset after fixture received request");
}

async function assertSourceFault(operation: Operation, kind: WireKind, fault: Fault) {
  const requested: string[] = [];
  const lateRequests: string[] = [];
  let elapsed = 0;
  let inboxReads = 0;
  let recovered = false;
  const injectFault = () => {
    if (recovered) return;
    if (fault === "at deadline") elapsed = 240_000;
    else transportError(fault);
  };
  const read: DispatchRead = async (_config, path) => {
    requested.push(path);
    if (elapsed >= 240_000) lateRequests.push(path);
    const url = new URL(path, "http://127.0.0.1");
    if (url.pathname === "/api/v1/inbox") {
      expect(url.searchParams.get("kind")).toBe(kind === "approval" ? "approval" : "ask");
      expect(url.searchParams.get("waiting_on")).toBe("human");
      inboxReads++;
      const full = url.searchParams.get("view") !== "keys";
      const target =
        operation === "waiting" ||
        (operation === "full" && full) ||
        (operation === "gap" && (recovered || inboxReads === 2));
      if (!target) return { status: "none_waiting" };
      injectFault();
      const rows = [inboxRow(first, kind), inboxRow(second, kind)];
      return !recovered && fault === "malformed"
        ? [{ ...rows[0], created_at: null }, rows[1]]
        : rows;
    }
    if (url.pathname === "/api/v1/events/log") {
      expect(url.searchParams.get("view")).toBe("ids");
      const after = Number(url.searchParams.get("after"));
      if (operation === "gap")
        return after < 12 ? [eventRow(12, kind === "approval" ? "question" : "approval")] : [];
      if (operation !== "event index" && operation !== "event detail") return [];
      if (operation === "event index") injectFault();
      const rows = [eventRow(11, kind), eventRow(12, kind)].filter(({ id }) => id > after);
      if (operation !== "event index" || recovered || fault !== "malformed") return rows;
      return rows.map((row) => (row.id === 11 ? { ...row, type: null } : row));
    }
    if (url.pathname === "/api/v2/events/11") {
      injectFault();
      if (!recovered && fault === "malformed") {
        return { ...eventDetail(11, kind, first), payload: null };
      }
      return eventDetail(11, kind, first);
    }
    if (url.pathname === "/api/v2/events/12") return eventDetail(12, kind, second);
    throw new Error(`Unexpected matrix request ${path}`);
  };
  const source = createDispatchKindSources(read)[kind === "approval" ? 0 : 1];
  const wake = fakeRuntime(
    [
      {
        kind: source.kind,
        mode: () => "shadow",
        waiting: () => source.readWaiting(scope),
        full: () => source.readFull(scope),
        fromEvent: (row) => source.fromEvents?.(row, scope) ?? Promise.resolve(null),
      },
    ],
    read,
    operation === "full",
    () => elapsed
  );
  const firstWake = await wake.execute();
  expect(requested.length).toBeGreaterThan(0);
  if (fault === "at deadline") {
    expect(firstWake).toMatchObject({ deadline_exceeded: true, work: [] });
    expect(lateRequests).toEqual([]);
  } else {
    const intact = fault === "malformed" || operation === "event detail";
    expect(firstWake.work.map(({ item }) => item)).toEqual(intact ? [ref(second)] : []);
    expect(wake.failures.some(({ type }) => type === "source_unreadable")).toBe(true);
  }
  recovered = true;
  elapsed = 0;
  inboxReads = 0;
  await wake.execute();
  const found = wake.records.filter(({ type }) => type === "found").map(({ item }) => item);
  expect(found.sort()).toEqual([ref(first), ref(second)].sort());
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
const matrix = [...sourceCases, ...createCases].flatMap(({ name, run }) =>
  faultNames.map((fault) => ({ name, fault, run }))
);

test.each(matrix)("$name after $fault", ({ run, fault }) => run(fault));
