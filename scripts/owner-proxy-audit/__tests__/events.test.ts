import { expect, test } from "bun:test";
import {
  auditHarness,
  comment,
  EVENTS,
  type EventRow,
  RUNNER_SESSION,
  SHADOW,
  shadowArgs,
} from "./fixtures/graph-items-audit.ts";

const { run, writeRuns, writeSnapshot } = auditHarness({ repository: false });

/** The operator's own session, which writes to Dispatch beside the runner and no wake names. */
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

test("check-shadow fails naming each write of the runner's Dispatch actor in the window", async () => {
  // The same writes by another actor are no write of the runner's.
  const operator = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: writesBy(OPERATOR),
    records: SHADOW,
  });
  expect(operator.output).toContain("check-shadow: PASS");
  expect(operator.code).toBe(0);

  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: writesBy(RUNNER_SESSION),
    records: SHADOW,
  });
  const faults = r.output.split("\n").filter((line) => line.startsWith("FAIL: "));
  expect(faults).toHaveLength(2);
  expect(faults[0]).toStartWith("FAIL: event 55 comment.created on ACME-5 at 2026-12-10T04:00:00");
  expect(faults[1]).toStartWith("FAIL: event 56 issue.created on ACME-6 at 2026-12-10T04:10:00");
  for (const fault of faults) expect(fault).toEndWith(`session ${RUNNER_SESSION}`);
  expect(r.code).toBe(1);
});

/** A document event made inside the window by the runner's actor. */
function documentEvent(type: string, project: string, name: string): EventRow {
  return {
    id: 57,
    issue_key: null,
    artifact_id: null,
    project,
    seq: 1,
    type,
    actor: { kind: "session", id: RUNNER_SESSION },
    notify: false,
    created_at: "2026-12-10T04:20:00.000000Z",
    payload: { name, version: { number: 2 } },
  };
}

test.each([
  [
    "an edit of the records project's record document",
    "artifact.version",
    "REC",
    "owner-proxy-record-2026-12-10.md",
    false,
  ],
  [
    "the records project's record document made",
    "artifact.created",
    "REC",
    "owner-proxy-record-2026-12-10.md",
    false,
  ],
  ["an edit of another document", "artifact.version", "REC", "plan.md", true],
  [
    "a record document of another project",
    "artifact.version",
    "ACME",
    "owner-proxy-record-2026-12-10.md",
    true,
  ],
  [
    "the record document renamed",
    "artifact.renamed",
    "REC",
    "owner-proxy-record-2026-12-10.md",
    true,
  ],
  [
    "the record document deleted",
    "artifact.deleted",
    "REC",
    "owner-proxy-record-2026-12-10.md",
    true,
  ],
])(
  "check-shadow reads %s by the runner's actor as a write: %p",
  async (_name, type, project, name, write) => {
    const events = [...EVENTS, documentEvent(type, project, name)].sort((a, b) => a.id - b.id);
    const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { events, records: SHADOW });
    const named = r.output.split("\n").some((line) => line.startsWith(`FAIL: event 57 ${type}`));
    expect(named).toBe(write);
    expect(r.code).toBe(write ? 1 : 0);
  }
);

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
  const inWindow = comment(22, "2026-12-10T00:01:00.000000Z", RUNNER_SESSION);
  const before = comment(26, "2026-12-09T23:58:00.000000Z", RUNNER_SESSION);
  const events = [...EVENTS, inWindow, before].sort((a, b) => a.id - b.id);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { events, records: SHADOW });
  expect(r.output).toContain(
    `FAIL: event 22 comment.created on ACME-5 at 2026-12-10T00:01:00.000000Z by the runner's Dispatch actor session ${RUNNER_SESSION}`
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
  const late = comment(1095, "2026-12-10T23:59:00.000000Z", RUNNER_SESSION);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: [...EVENTS, ...page, late, update(1096, "2026-12-11T01:00:00.000000Z")],
    records: SHADOW,
  });
  expect(r.output).toContain(
    `FAIL: event 1095 comment.created on ACME-5 at 2026-12-10T23:59:00.000000Z by the runner's Dispatch actor session ${RUNNER_SESSION}`
  );
  expect(r.code).toBe(1);
});

/** The fixture's events up to the window's end, then a person's edit made at `at` as event 80. */
function horizonAt(at: string): EventRow[] {
  const last: EventRow = {
    id: 80,
    issue_key: "ACME-4",
    artifact_id: null,
    project: "ACME",
    seq: 5,
    type: "issue.updated",
    actor: { kind: "user", id: "ada@example.org" },
    notify: false,
    created_at: at,
    payload: { status: "done" },
  };
  return [...EVENTS.filter((e) => e.created_at < "2026-12-11"), last];
}

test.each([
  ["inside the window", "2026-12-10T06:00:00.000000Z"],
  ["past --until by less than the log's skew", "2026-12-11T00:04:00.000000Z"],
])(
  "check-shadow is unknown, naming the horizon and --until, when the log's horizon is %s",
  async (_, at) => {
    const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
      events: horizonAt(at),
      records: SHADOW,
    });
    expect(r.output).toContain("check-shadow: UNKNOWN");
    const gap = r.output.split("\n").find((line) => line.includes("safe horizon"));
    expect(gap).toStartWith("UNKNOWN: ");
    expect(gap).toContain(`event 80 made ${at}`);
    expect(gap).toContain("--until 2026-12-11T00:00:00.000Z");
    expect(r.code).toBe(2);
  }
);

test("check-shadow reads the window as before once the log's horizon is past --until by its skew", async () => {
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: horizonAt("2026-12-11T00:06:00.000000Z"),
    records: SHADOW,
  });
  expect(r.output).toContain("check-shadow: PASS");
  expect(r.output).not.toContain("safe horizon");
  expect(r.code).toBe(0);
});

test("check-shadow is unknown when a full page of the window is followed by an empty one, never reading the window as whole", async () => {
  // After event 20 the log holds events 30 to 60 and 996 operator comments of the window: one full
  // page of 1,000, all before --until, and then nothing.
  const page = Array.from({ length: 996 }, (_, i) =>
    comment(100 + i, "2026-12-10T06:00:00.000000Z", OPERATOR)
  );
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), {
    events: [...EVENTS.filter((e) => e.created_at < "2026-12-11"), ...page],
    records: SHADOW,
  });
  expect(r.output).toContain("check-shadow: UNKNOWN");
  const gap = r.output.split("\n").find((line) => line.includes("safe horizon"));
  expect(gap).toStartWith("UNKNOWN: ");
  expect(gap).toContain("event 1095 made 2026-12-10T06:00:00.000000Z");
  expect(r.code).toBe(2);
});
