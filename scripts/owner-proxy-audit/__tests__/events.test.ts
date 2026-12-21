import { expect, test } from "bun:test";
import {
  auditHarness,
  comment,
  EVENTS,
  type EventRow,
  SHADOW,
  shadowArgs,
  WAKE_SESSION,
} from "./fixtures/graph-items-audit.ts";

const { run, writeRuns, writeSnapshot } = auditHarness({ repository: false });

/** The operator's own session, which writes to Dispatch beside the wakes and no wake names. */
const OPERATOR = "019a0000-0000-7000-8000-0000000000e9";
const OPENED_ASK = "019a0000-0000-7000-8000-00000000a5e1";

/** A comment and an issue made inside the window by the session `session`. */
function writesBy(session: string): EventRow[] {
  const issue: EventRow = {
    id: 56,
    issue_key: "ACME-6",
    artifact_id: null,
    project: "ACME",
    seq: 1,
    type: "issue.created",
    actor: { kind: "session", id: session },
    notify: false,
    created_at: "2026-12-10T04:10:00.000000Z",
    payload: { key: "ACME-6", title: "Renew the contract" },
  };
  return [...EVENTS, comment(55, "2026-12-10T04:00:00.000000Z", session), issue].sort(
    (a, b) => a.id - b.id
  );
}

test("check-shadow fails naming each write of a wake's Dispatch actor in the window", async () => {
  // The same writes by another actor are no write of a wake's.
  const operator = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: writesBy(OPERATOR),
    records: SHADOW,
  });
  expect(operator.output).toContain("check-shadow: PASS");
  expect(operator.code).toBe(0);

  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: writesBy(WAKE_SESSION),
    records: SHADOW,
  });
  const faults = r.output.split("\n").filter((line) => line.startsWith("FAIL: "));
  expect(faults).toHaveLength(2);
  expect(faults[0]).toStartWith("FAIL: event 55 comment.created on ACME-5 at 2026-12-10T04:00:00");
  expect(faults[1]).toStartWith("FAIL: event 56 issue.created on ACME-6 at 2026-12-10T04:10:00");
  for (const fault of faults) expect(fault).toEndWith(`session ${WAKE_SESSION}`);
  expect(r.code).toBe(1);
});

function withAskOpened(question: unknown): EventRow[] {
  const opened: EventRow = {
    id: 45,
    issue_key: null,
    artifact_id: null,
    project: "REC",
    seq: 9,
    type: "ask.opened",
    actor: { kind: "session", id: OPERATOR },
    notify: false,
    created_at: "2026-12-10T02:30:00.000000Z",
    payload: { id: OPENED_ASK, kind: "question", question },
  };
  return [...EVENTS, opened].sort((a, b) => a.id - b.id);
}

test("check-shadow fails naming an ask opened with a marker line, whoever opened it", async () => {
  const state = writeRuns();
  const control = await run(shadowArgs(state, writeSnapshot()), {
    events: withAskOpened("Renew the contract?"),
    records: SHADOW,
  });
  expect(control.output).toContain("check-shadow: PASS");
  expect(control.code).toBe(0);

  const r = await run(shadowArgs(state, writeSnapshot()), {
    events: withAskOpened("Renew the contract?\n\nOwner proxy graph item: questions/b.md"),
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: event 45 ask.opened at 2026-12-10T02:30:00.000000Z by session ${OPERATOR} opens ask ${OPENED_ASK} with the marker line of questions/b.md`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-shadow is unknown on an opened ask whose question it cannot read", async () => {
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: withAskOpened(null),
    records: SHADOW,
  });
  expect(r.output).toMatch(/^UNKNOWN: event 45 ask\.opened at \S+ carries no question/m);
  expect(r.code).toBe(2);
});

test("check-shadow reads an event of the window whose id is below that of an event made before the window", async () => {
  // Event 26 was made two minutes before event 22, and before the window: it is read and left out.
  const inWindow = comment(22, "2026-12-10T00:01:00.000000Z", WAKE_SESSION);
  const before = comment(26, "2026-12-09T23:58:00.000000Z", WAKE_SESSION);
  const events = [...EVENTS, inWindow, before].sort((a, b) => a.id - b.id);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { events, records: SHADOW });
  expect(r.output).toContain(
    `FAIL: event 22 comment.created on ACME-5 at 2026-12-10T00:01:00.000000Z by a wake's Dispatch actor session ${WAKE_SESSION}`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-shadow reads on past a full page that ends just after the window", async () => {
  const update = (id: number, created_at: string): EventRow => ({
    id,
    issue_key: "ACME-4",
    artifact_id: null,
    project: "ACME",
    seq: id,
    type: "issue.updated",
    actor: { kind: "user", id: "ada@example.org" },
    notify: false,
    created_at,
    payload: { status: "in_progress" },
  });
  // The first page after event 20 holds events 30 to 70 and 100 to 1094; event 1094 was made a
  // minute after the window, event 1095 a minute before its end, and event 1096, an hour after
  // it, places the log's horizon past the window.
  const page = Array.from({ length: 995 }, (_, i) =>
    update(100 + i, i === 994 ? "2026-12-11T00:01:00.000000Z" : "2026-12-10T06:00:00.000000Z")
  );
  const late = comment(1095, "2026-12-10T23:59:00.000000Z", WAKE_SESSION);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: [...EVENTS, ...page, late, update(1096, "2026-12-11T01:00:00.000000Z")],
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: event 1095 comment.created on ACME-5 at 2026-12-10T23:59:00.000000Z by a wake's Dispatch actor session ${WAKE_SESSION}`
  );
  expect(r.code).toBe(1);
});
