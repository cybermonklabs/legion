import { describe, expect, test } from "bun:test";
import type { SessionAnswer } from "@legion/contracts";
import { renderSessionAnswers, sessionAnswersWindow } from "@legion/envoy-client/session-answers";
import { HANDOFF_PROMPT, userTextMessage } from "@legion/pi-shared/context-request";
import type { HostEntry } from "@legion/pi-shared/pi-types";
import { foldReducer } from "@legion/pi-shared/session-reducers";
import {
  type CarriedAnswers,
  withSessionAnswers,
} from "../../pi-envoy/src/session-answers-context";
import {
  answersSentEntry,
  ask,
  branchOf,
  ITEM,
  recordedFor,
  requestOf,
  skill,
} from "../../pi-envoy/test/session-answers-requests";
import {
  controllerRecordsReducer,
  EVENT_PAGE,
  FIRST_READ_LOOKBACK_MS,
  OUTCOME_UNREAD,
  REQUEST_LABEL,
  REREAD_ENTRY,
  REREAD_MARKER,
  type RecordsClient,
  type RecordsRead,
  type RereadMemory,
  readOpenRecords,
  rereadRecords,
  rereadText,
} from "./controller-open-records";

const PROJECT = "ACME";
const START = Date.parse("2026-12-05T10:00:00.000Z");
const HOUR = 60 * 60 * 1_000;
const iso = (ms: number) => new Date(ms).toISOString();

/** An ask on an issue, as `GET /api/v1/issues/{key}/asks` lists it. */
interface FakeAsk {
  readonly id: string;
  readonly state: "open" | "answered" | "resolved";
  readonly question: string;
  readonly answer?: {
    readonly selected: readonly string[];
    readonly text: string | null;
    readonly at: string;
  };
  readonly resolution?: { readonly kind: string; readonly reason: string; readonly at: string };
}

/** An event of an issue, as `GET /api/v1/issues/{key}/events` lists it. */
interface FakeEvent {
  readonly seq: number;
  readonly type: string;
  readonly created_at: string;
  readonly payload: Readonly<Record<string, unknown>>;
}

/** An issue of the project, with the session that filed it, its asks, its messages and its events.
 *  A read at a cut sees the issue as its newest event at the cut that carries its labels left it,
 *  and sees no issue that has no such event. */
interface FakeIssue {
  readonly key: string;
  readonly title: string;
  status: string;
  labels: string[];
  closed_at: string | null;
  readonly created_by: string;
  readonly asks: FakeAsk[];
  readonly messages: { readonly created_at: string; readonly body: string }[];
  readonly events: FakeEvent[];
}

function issue(key: string, title: string, createdBy: string, labels = [REQUEST_LABEL]): FakeIssue {
  return {
    key,
    title,
    status: "todo",
    labels,
    closed_at: null,
    created_by: createdBy,
    asks: [],
    messages: [],
    events: [],
  };
}

/** Appends an event to `each`'s log, at the next sequence. */
function event(each: FakeIssue, type: string, at: number, payload: Record<string, unknown>) {
  each.events.push({ seq: each.events.length + 1, type, created_at: iso(at), payload });
}

/** The row of `each` as a list at `cut` gives it, or undefined where it held no labels then. */
function rowAt(each: FakeIssue, cut: number) {
  const before = each.events.filter((one) => Date.parse(one.created_at) <= cut);
  const state = before.findLast(
    (one) => one.type.startsWith("issue.") && Array.isArray(one.payload.labels)
  );
  if (state === undefined) return undefined;
  return {
    key: each.key,
    title: each.title,
    status: String(state.payload.status ?? "todo"),
    labels: state.payload.labels as string[],
    closed_at: (state.payload.closed_at as string | null | undefined) ?? null,
    created_by: each.created_by,
    last_seq: before.at(-1)?.seq ?? 0,
  };
}

/** A Dispatch holding one project's issues in memory, answering the routes the re-read reads as
 *  the server does, and recording each read. */
function fakeDispatch(issues: FakeIssue[]) {
  const calls: string[] = [];
  let failWith: Error | undefined;
  let failAsksOf: string | undefined;
  let failEventsOf: string | undefined;
  let hang = false;
  const client: RecordsClient = {
    async readRoute(path) {
      calls.push(path);
      if (hang) return new Promise(() => undefined);
      if (failWith !== undefined) throw failWith;
      const url = new URL(path, "http://dispatch.test");
      if (url.pathname === "/api/v1/issues") {
        const project = url.searchParams.get("project");
        const label = url.searchParams.get("label") ?? "";
        const asOf = url.searchParams.get("as_of");
        if (asOf !== null) {
          const rows = issues
            .filter((each) => each.key.startsWith(`${project}-`))
            .map((each) => rowAt(each, Date.parse(asOf)))
            .filter(
              (row) =>
                row?.labels.includes(label) &&
                (url.searchParams.get("open") !== "true" || row.closed_at === null)
            );
          return { payload: rows };
        }
        const since = url.searchParams.get("closed_since");
        const rows = issues.filter(
          (each) =>
            each.key.startsWith(`${project}-`) &&
            each.labels.includes(label) &&
            (url.searchParams.get("open") === "true"
              ? each.closed_at === null
              : since !== null &&
                each.closed_at !== null &&
                Date.parse(each.closed_at) >= Date.parse(since))
        );
        return {
          payload: rows.map(({ asks: _a, messages: _m, events, ...row }) => ({
            ...row,
            last_seq: events.at(-1)?.seq ?? 0,
          })),
        };
      }
      const [, key, part] =
        /^\/api\/v1\/issues\/([^/]+)\/(asks|messages|events)$/.exec(url.pathname) ?? [];
      const found = issues.find((each) => each.key === key);
      if (found === undefined) throw new Error(`no route for GET ${path}`);
      if (part === "asks") {
        if (failAsksOf === key) throw new Error("the asks read timed out");
        return { payload: found.asks };
      }
      if (part === "events") {
        if (failEventsOf === key) throw new Error("the events read timed out");
        const limit = Number(url.searchParams.get("limit") ?? "200");
        const after = Number(url.searchParams.get("after") ?? "0");
        return {
          payload: found.events.filter((one) => one.seq > after).slice(0, limit),
        };
      }
      return {
        payload: found.messages.map((message, index) => ({
          message: { id: `m-${index}`, ...message },
          replies: [],
        })),
      };
    },
  };
  return {
    client,
    calls,
    failWith: (error: Error | undefined) => {
      failWith = error;
    },
    failAsksOf: (key: string | undefined) => {
      failAsksOf = key;
    },
    failEventsOf: (key: string | undefined) => {
      failEventsOf = key;
    },
    hang: () => {
      hang = true;
    },
  };
}

function custom(customType: string, data: unknown) {
  return { type: "custom", customType, data, id: `e-${customType}`, parentId: null };
}

function messageEntry(message: { readonly role: string; readonly timestamp: number }) {
  return { type: "message", id: `m-${message.timestamp}`, parentId: null, message };
}

const user = (timestamp: number) => ({
  role: "user",
  timestamp,
  content: [{ type: "text", text: `turn ${timestamp}` }],
});
const assistant = (timestamp: number) => ({
  role: "assistant",
  timestamp,
  content: [{ type: "text", text: "ok" }],
});

/** The text of the last message `sent` carries, where it is a re-read. */
function lastReread(sent: readonly unknown[] | undefined): string {
  const last = sent?.at(-1) as { content?: { text?: string }[] } | undefined;
  const text = last?.content?.[0]?.text ?? "";
  if (!text.startsWith(REREAD_MARKER)) throw new Error(`the request ends with no re-read: ${text}`);
  return text;
}

/**
 * One session of the controller on `dispatch`: its branch, which holds `messages` and the entries
 * its requests record, and its memory, empty as a process holds it at its start. `branch` is the
 * transcript a resumed process reads back; a new session starts with none.
 */
function session(
  dispatch: ReturnType<typeof fakeDispatch>,
  clock: { now: number },
  branch: unknown[] = []
) {
  const reducer = controllerRecordsReducer((operation) => new Error(operation));
  const memory: RereadMemory = { text: undefined, due: true, readAt: undefined };
  const since: string[] = [];
  const reread = (sent: readonly unknown[], options: { readonly compacting?: boolean } = {}) =>
    rereadRecords(
      {
        messages: sent,
        history: () => reducer.read(foldReducer(reducer, [], branch), clock.now, sent),
        compacting: options.compacting ?? false,
        read: (from) => {
          since.push(from);
          return readOpenRecords(dispatch.client, PROJECT, from, { now: () => clock.now });
        },
        record: (customType, data) => branch.push(custom(customType, data)),
        project: PROJECT,
        now: () => clock.now,
      },
      memory
    );
  return { branch, memory, since, reread };
}

describe("a read of the open records", () => {
  test("finds each open issue with the label, and its open asks, whichever session filed it", async () => {
    const raise = issue("ACME-1", "Raise ACME-7 to P1", "ses_old");
    raise.asks.push({ id: "a-1", state: "open", question: "Which release takes it?" });
    const pause = issue("ACME-2", "Pause BET until Monday", "ses_new");
    const unlabelled = issue("ACME-3", "Fix the flaky test", "ses_old", []);
    const dispatch = fakeDispatch([raise, pause, unlabelled]);
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR), {
      now: () => START,
    });
    expect(read).toEqual({
      kind: "read",
      at: iso(START),
      since: iso(START - HOUR),
      open: [
        {
          key: "ACME-1",
          title: "Raise ACME-7 to P1",
          status: "todo",
          asks: [{ id: "a-1", question: "Which release takes it?" }],
        },
        { key: "ACME-2", title: "Pause BET until Monday", status: "todo", asks: [] },
      ],
      closed: [],
    });
    // Each read names the project and the label, and no session.
    for (const path of dispatch.calls) expect(path).not.toContain("session");
    expect(dispatch.calls.filter((path) => path.startsWith("/api/v1/issues?"))).toEqual([
      `/api/v1/issues?project=ACME&label=${REQUEST_LABEL}&open=true`,
      `/api/v1/issues?project=ACME&label=${REQUEST_LABEL}&closed_since=${encodeURIComponent(iso(START - HOUR))}`,
      `/api/v1/issues?project=ACME&label=${REQUEST_LABEL}&open=true&as_of=${encodeURIComponent(iso(START - HOUR))}`,
    ]);
  });

  test("names the records closed since the last read with their outcomes, and none closed before it", async () => {
    const done = issue("ACME-1", "Raise ACME-7 to P1", "ses_old");
    done.status = "done";
    done.closed_at = iso(START - 10 * 60 * 1_000);
    done.messages.push(
      { created_at: iso(START - 3 * HOUR), body: "Working on it." },
      {
        created_at: iso(START - 11 * 60 * 1_000),
        body: "done: ACME-7 is P1,\nas the board shows.",
      },
      { created_at: iso(START - 5 * 60 * 1_000), body: "A comment after the close." }
    );
    const silent = issue("ACME-4", "Drop the old flag", "ses_old");
    silent.status = "done";
    silent.closed_at = iso(START - 20 * 60 * 1_000);
    const before = issue("ACME-2", "Pause BET until Monday", "ses_old");
    before.status = "done";
    before.closed_at = iso(START - 2 * HOUR);
    const open = issue("ACME-3", "Admit the P0 fix", "ses_new");
    open.asks.push(
      {
        id: "a-1",
        state: "answered",
        question: "Admit it now or after the release?",
        answer: {
          selected: ["Now"],
          text: "It blocks the release.",
          at: iso(START - 30 * 60 * 1_000),
        },
      },
      {
        id: "a-2",
        state: "resolved",
        question: "Is ACME-9 the same work?",
        resolution: {
          kind: "declined",
          reason: "The person chose not to answer.",
          at: iso(START - 15 * 60 * 1_000),
        },
      },
      {
        id: "a-3",
        state: "answered",
        question: "Is the board right?",
        answer: { selected: ["Yes"], text: null, at: iso(START - 3 * HOUR) },
      }
    );
    const dispatch = fakeDispatch([done, silent, before, open]);
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR), {
      now: () => START,
    });
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.closed).toEqual([
      {
        kind: "issue",
        key: "ACME-1",
        title: "Raise ACME-7 to P1",
        closedAt: iso(START - 10 * 60 * 1_000),
        outcome: "done: ACME-7 is P1, as the board shows.",
      },
      {
        kind: "issue",
        key: "ACME-4",
        title: "Drop the old flag",
        closedAt: iso(START - 20 * 60 * 1_000),
        outcome: undefined,
      },
      {
        kind: "ask",
        issue: "ACME-3",
        id: "a-1",
        question: "Admit it now or after the release?",
        state: "answered",
        at: iso(START - 30 * 60 * 1_000),
        outcome: "Now; It blocks the release.",
      },
      {
        kind: "ask",
        issue: "ACME-3",
        id: "a-2",
        question: "Is ACME-9 the same work?",
        state: "declined",
        at: iso(START - 15 * 60 * 1_000),
        outcome: "The person chose not to answer.",
      },
    ]);
    const text = rereadText(PROJECT, read);
    expect(text).toContain("- dispatch://ACME-3 · todo · Admit the P0 fix");
    expect(text).toContain(
      "- dispatch://ACME-1 · Raise ACME-7 to P1: closed at 2026-12-05T09:50:00.000Z. Outcome: done: ACME-7 is P1, as the board shows."
    );
    expect(text).toContain("dispatch://ACME-3/ask/a-2");
    expect(text).not.toContain("ACME-2");
    expect(text).not.toContain("a-3");
  });

  test("names an existing issue whose label came off since the last read as a closed record, with the comment written before it", async () => {
    const minutes = (count: number) => START - count * 60 * 1_000;
    const labels = ["legion", REQUEST_LABEL];
    // An existing issue a person asked about: labelled before the last read, its outcome posted
    // and the label taken off after it, and a comment after that, which is no outcome.
    const resumed = issue("ACME-5", "Speed up the CI cache", "ses_architect", ["legion"]);
    event(resumed, "issue.created", START - 30 * HOUR, { labels: ["legion"], status: "todo" });
    event(resumed, "issue.updated", START - 2 * HOUR, { labels, status: "in_progress" });
    event(resumed, "comment.created", minutes(50), { body: "A person asks to resume it." });
    event(resumed, "issue.updated", minutes(40), { labels, status: "todo" });
    event(resumed, "message.created", minutes(20), {
      body: "done: its team is back,\nand ACME-5 runs again.",
    });
    event(resumed, "issue.updated", minutes(15), { labels: ["legion"], status: "in_progress" });
    event(resumed, "comment.created", minutes(5), { body: "A later review comment." });
    // Still labelled: an open record, not a closed one.
    const held = issue("ACME-6", "Pause the nightly run", "ses_old");
    event(held, "issue.updated", START - 3 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    // Closed with the label on it: the closed-issue list names it, once.
    const filed = issue("ACME-7", "Raise ACME-9 to P1", "ses_old");
    event(filed, "issue.created", START - 3 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    event(filed, "issue.closed", minutes(10), {
      labels: [REQUEST_LABEL],
      status: "done",
      closed_at: iso(minutes(10)),
    });
    filed.status = "done";
    filed.closed_at = iso(minutes(10));
    // Labelled only after the last read: no read at that time holds it.
    const later = issue("ACME-8", "Answer the person on the board", "ses_old", []);
    event(later, "issue.updated", minutes(30), { labels: [REQUEST_LABEL], status: "todo" });
    event(later, "issue.updated", minutes(25), { labels: [], status: "todo" });
    const dispatch = fakeDispatch([resumed, held, filed, later]);
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR), {
      now: () => START,
    });
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.open.map((record) => record.key)).toEqual(["ACME-6"]);
    expect(read.closed).toEqual([
      {
        kind: "issue",
        key: "ACME-7",
        title: "Raise ACME-9 to P1",
        closedAt: iso(minutes(10)),
        outcome: undefined,
      },
      {
        kind: "label",
        key: "ACME-5",
        title: "Speed up the CI cache",
        at: iso(minutes(15)),
        outcome: "done: its team is back, and ACME-5 runs again.",
      },
    ]);
    // The issue's events are read from its newest event at the last read's time.
    expect(dispatch.calls).toContain(`/api/v1/issues/ACME-5/events?after=2&limit=${EVENT_PAGE}`);
    // The re-read message carries the record's own values: its link, when the label came off and
    // its outcome.
    const text = rereadText(PROJECT, read);
    for (const value of [
      "dispatch://ACME-5 ",
      iso(minutes(15)),
      "done: its team is back, and ACME-5 runs again.",
    ]) {
      expect(text).toContain(value);
    }
  });

  test("reads an unlabelled issue's events page by page, and names one whose events could not be read", async () => {
    const long = issue("ACME-5", "Speed up the CI cache", "ses_old", []);
    event(long, "issue.updated", START - 2 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    for (let index = 0; index < EVENT_PAGE + 10; index += 1) {
      event(long, "comment.created", START - HOUR + index * 1_000, { body: `note ${index}` });
    }
    event(long, "issue.updated", START - 10 * 60 * 1_000, { labels: [], status: "todo" });
    const broken = issue("ACME-6", "Pause the nightly run", "ses_old", []);
    event(broken, "issue.updated", START - 2 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    event(broken, "issue.updated", START - 20 * 60 * 1_000, { labels: [], status: "todo" });
    const dispatch = fakeDispatch([long, broken]);
    dispatch.failEventsOf("ACME-6");
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - 90 * 60 * 1_000));
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.closed).toEqual([
      {
        kind: "label",
        key: "ACME-5",
        title: "Speed up the CI cache",
        at: iso(START - 10 * 60 * 1_000),
        outcome: `note ${EVENT_PAGE + 9}`,
      },
      {
        kind: "label",
        key: "ACME-6",
        title: "Pause the nightly run",
        at: undefined,
        outcome: { failed: "the events read timed out" },
      },
    ]);
    expect(
      dispatch.calls.filter((path) => path.startsWith("/api/v1/issues/ACME-5/events"))
    ).toEqual([
      `/api/v1/issues/ACME-5/events?after=1&limit=${EVENT_PAGE}`,
      `/api/v1/issues/ACME-5/events?after=${EVENT_PAGE + 1}&limit=${EVENT_PAGE}`,
    ]);
    // The re-read message carries the record whose events could not be read, with the reason.
    const text = rereadText(PROJECT, read);
    for (const value of ["dispatch://ACME-6 ", "the events read timed out"]) {
      expect(text).toContain(value);
    }
  });

  test("names each time the label came off an issue that holds it again, with each one's own outcome", async () => {
    const minutes = (count: number) => START - count * 60 * 1_000;
    const reused = issue("ACME-5", "Speed up the CI cache", "ses_old");
    event(reused, "issue.updated", START - 2 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    event(reused, "comment.created", minutes(50), { id: "c-1", body: "first outcome marker" });
    event(reused, "issue.updated", minutes(45), { labels: [], status: "todo" });
    event(reused, "comment.created", minutes(40), {
      id: "c-2",
      body: "written with the label off",
    });
    event(reused, "issue.updated", minutes(35), { labels: [REQUEST_LABEL], status: "todo" });
    event(reused, "message.created", minutes(30), { id: "m-1", body: "second outcome marker" });
    event(reused, "issue.updated", minutes(25), { labels: [], status: "todo" });
    event(reused, "issue.updated", minutes(20), { labels: [REQUEST_LABEL], status: "todo" });
    const dispatch = fakeDispatch([reused]);
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.open.map((record) => record.key)).toEqual(["ACME-5"]);
    expect(read.closed).toEqual([
      {
        kind: "label",
        key: "ACME-5",
        title: "Speed up the CI cache",
        at: iso(minutes(45)),
        outcome: "first outcome marker",
      },
      {
        kind: "label",
        key: "ACME-5",
        title: "Speed up the CI cache",
        at: iso(minutes(25)),
        outcome: "second outcome marker",
      },
    ]);
  });

  test("takes an outcome as it stood when the label came off: an edit before applies, a deleted one is passed over, and an edit after changes nothing", async () => {
    const minutes = (count: number) => START - count * 60 * 1_000;
    const edited = issue("ACME-5", "Speed up the CI cache", "ses_old", []);
    event(edited, "issue.updated", START - 2 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    event(edited, "comment.created", minutes(50), { id: "c-1", body: "kept outcome, first words" });
    event(edited, "comment.created", minutes(45), { id: "c-2", body: "a comment deleted later" });
    event(edited, "comment.edited", minutes(40), { id: "c-1", body: "kept outcome, edited words" });
    event(edited, "comment.deleted", minutes(35), { id: "c-2" });
    event(edited, "issue.updated", minutes(30), { labels: [], status: "todo" });
    event(edited, "comment.edited", minutes(20), {
      id: "c-1",
      body: "words changed after removal",
    });
    const dispatch = fakeDispatch([edited]);
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.closed).toEqual([
      {
        kind: "label",
        key: "ACME-5",
        title: "Speed up the CI cache",
        at: iso(minutes(30)),
        outcome: "kept outcome, edited words",
      },
    ]);
  });

  // What was posted before the last read is not read: a first record with nothing posted since
  // says its outcome was not read, whatever was posted, edited or labelled before that read.
  for (const [name, before] of [
    [
      "an outcome posted before the last read, unchanged",
      [["comment.created", "c-1", "posted before the read"]],
    ],
    [
      "an outcome posted and edited before the last read",
      [
        ["comment.created", "c-1", "first words"],
        ["comment.edited", "c-1", "edited before the read"],
      ],
    ],
    [
      "an outcome posted before the last read and edited after the removal",
      [["comment.created", "c-1", "posted before the read"]],
    ],
    [
      "a comment posted before the label went on",
      [["comment.created", "c-1", "unrelated comment"]],
    ],
  ] as const) {
    test(`a first record whose outcome no read event holds says its outcome was not read: ${name}`, async () => {
      const minutes = (count: number) => START - count * 60 * 1_000;
      const record = issue("ACME-5", "Speed up the CI cache", "ses_old", []);
      const unlabelledFirst = name.startsWith("a comment posted before the label");
      if (unlabelledFirst)
        event(record, "issue.updated", START - 4 * HOUR, { labels: [], status: "todo" });
      else
        event(record, "issue.updated", START - 4 * HOUR, {
          labels: [REQUEST_LABEL],
          status: "todo",
        });
      before.forEach(([type, id, body], index) => {
        event(record, type, START - 3 * HOUR + index * 60_000, { id, body });
      });
      if (unlabelledFirst) {
        event(record, "issue.updated", START - 2 * HOUR, {
          labels: [REQUEST_LABEL],
          status: "todo",
        });
      }
      event(record, "issue.updated", minutes(30), { labels: [], status: "todo" });
      if (name.endsWith("edited after the removal")) {
        event(record, "comment.edited", minutes(20), { id: "c-1", body: "edited after removal" });
      }
      const dispatch = fakeDispatch([record]);
      const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
      if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
      expect(read.closed).toEqual([
        {
          kind: "label",
          key: "ACME-5",
          title: "Speed up the CI cache",
          at: iso(minutes(30)),
          outcome: OUTCOME_UNREAD,
        },
      ]);
      // No read reaches back before the last read.
      expect(dispatch.calls.filter((path) => path.includes("before="))).toEqual([]);
      // The re-read message names the record by its link, for a read of its outcome.
      expect(rereadText(PROJECT, read)).toContain("dispatch://ACME-5 ");
    });
  }

  test("an issue closed with the label whose events cannot be read says, on its closed record, that a record may be missing", async () => {
    const closed = issue("ACME-5", "Speed up the CI cache", "ses_old");
    event(closed, "issue.updated", START - 2 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    closed.status = "done";
    closed.closed_at = iso(START - 10 * 60 * 1_000);
    const dispatch = fakeDispatch([closed]);
    dispatch.failEventsOf("ACME-5");
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.closed).toEqual([
      {
        kind: "issue",
        key: "ACME-5",
        title: "Speed up the CI cache",
        closedAt: iso(START - 10 * 60 * 1_000),
        outcome: undefined,
        history: { failed: "the events read timed out" },
      },
    ]);
    expect(rereadText(PROJECT, read)).toContain("the events read timed out");
  });

  test("an issue still labelled whose events cannot be read is an open record that says a closed one may be missing", async () => {
    const held = issue("ACME-5", "Speed up the CI cache", "ses_old");
    event(held, "issue.updated", START - 2 * HOUR, { labels: [REQUEST_LABEL], status: "todo" });
    const dispatch = fakeDispatch([held]);
    dispatch.failEventsOf("ACME-5");
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.open).toEqual([
      {
        key: "ACME-5",
        title: "Speed up the CI cache",
        status: "todo",
        asks: [],
        history: { failed: "the events read timed out" },
      },
    ]);
    expect(read.closed).toEqual([]);
    expect(rereadText(PROJECT, read)).toContain("the events read timed out");
  });

  test("names one issue's asks that could not be read on that issue, and reads the rest", async () => {
    const raise = issue("ACME-1", "Raise ACME-7 to P1", "ses_old");
    const pause = issue("ACME-2", "Pause BET until Monday", "ses_old");
    pause.asks.push({ id: "a-1", state: "open", question: "Until which Monday?" });
    const dispatch = fakeDispatch([raise, pause]);
    dispatch.failAsksOf("ACME-1");
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
    if (read.kind !== "read") throw new Error(`the read failed: ${read.reason}`);
    expect(read.open.map((record) => record.asks)).toEqual([
      { failed: "the asks read timed out" },
      [{ id: "a-1", question: "Until which Monday?" }],
    ]);
    expect(rereadText(PROJECT, read)).toContain(
      "Its asks could not be read: the asks read timed out."
    );
  });

  test("a read that fails is a failed read with its reason, never a read of no records", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    dispatch.failWith(new Error("connect ECONNREFUSED"));
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR));
    expect(read).toEqual({ kind: "failed", reason: "connect ECONNREFUSED" });
    const text = rereadText(PROJECT, read);
    expect(text).toStartWith(REREAD_MARKER);
    expect(text).toContain("could not be read from Dispatch: connect ECONNREFUSED");
    expect(text).not.toContain("None is open");
    // A failed read names no time, so the same failure again is the same text.
    expect(rereadText(PROJECT, read)).toBe(text);
  });

  test("a read that outlasts its deadline is a failed read that names the deadline", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    dispatch.hang();
    const started = performance.now();
    const read = await readOpenRecords(dispatch.client, PROJECT, iso(START - HOUR), {
      deadlineMs: 50,
    });
    expect(read).toEqual({ kind: "failed", reason: "Dispatch did not answer within 50 ms" });
    expect(performance.now() - started).toBeLessThan(2_000);
  });

  test("an answer that is no list fails the read", async () => {
    const client: RecordsClient = {
      readRoute: async () => ({ payload: { issues: [], total: 0 } }),
    };
    const read: RecordsRead = await readOpenRecords(client, PROJECT, iso(START - HOUR));
    expect(read.kind).toBe("failed");
  });
});

describe("the re-read in a model request", () => {
  test("the first request carries the job and the open records after its last message, and the request after it rebuilds them in place", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const clock = { now: START };
    const s = session(dispatch, clock, [messageEntry(user(1))]);
    const sent = await s.reread([user(1)]);
    expect(sent).toHaveLength(2);
    const text = lastReread(sent);
    expect(text).toContain("Your job is the controller part of your system prompt.");
    expect(text).toContain("- dispatch://ACME-1 · todo · Raise ACME-7 to P1");
    // A process with no read of its own takes closed records from a day back.
    expect(s.since).toEqual([iso(START - FIRST_READ_LOOKBACK_MS)]);

    s.branch.push(messageEntry(assistant(2)), messageEntry(user(3)));
    const calls = dispatch.calls.length;
    expect(await s.reread([user(1), assistant(2), user(3)])).toEqual([
      user(1),
      userTextMessage(text),
      assistant(2),
      user(3),
    ]);
    // Nothing was due and the request holds its re-read, so nothing was read again.
    expect(dispatch.calls).toHaveLength(calls);
  });

  test("after a compaction summarized the message its record names, the next request reads the records again, with the ones closed since", async () => {
    const raise = issue("ACME-1", "Raise ACME-7 to P1", "ses_old");
    const pause = issue("ACME-2", "Pause BET until Monday", "ses_old");
    const dispatch = fakeDispatch([raise, pause]);
    const clock = { now: START };
    const s = session(dispatch, clock, [messageEntry(user(1))]);
    await s.reread([user(1)]);
    // The controller closes one record with its outcome; then the host compacts.
    clock.now = START + HOUR;
    pause.status = "done";
    pause.closed_at = iso(START + 30 * 60 * 1_000);
    pause.messages.push({ created_at: iso(START + 29 * 60 * 1_000), body: "declined: BET runs." });
    const summary = { role: "compactionSummary", timestamp: 5, summary: "earlier work" };
    s.branch.push(messageEntry(assistant(6)));
    const compacted = [summary, assistant(6)];
    // Negative control: the compacted request alone holds no open record.
    expect(JSON.stringify(compacted)).not.toContain("ACME-1");
    const sent = await s.reread(compacted);
    const text = lastReread(sent);
    expect(sent).toEqual([...compacted, userTextMessage(text)]);
    expect(text).toContain("- dispatch://ACME-1 · todo · Raise ACME-7 to P1");
    expect(text).toContain("dispatch://ACME-2 · Pause BET until Monday: closed at");
    expect(text).toContain("Outcome: declined: BET runs.");
    // The second read takes closed records since the first.
    expect(s.since).toEqual([iso(START - FIRST_READ_LOOKBACK_MS), iso(START)]);
  });

  // `fresh_session` gives the controller a new session id, with no transcript. Its first request
  // finds the records the earlier session filed, since the read names the label, not a session.
  test("a new session of the controller finds the records its earlier session filed", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const clock = { now: START };
    const earlier = session(dispatch, clock, [messageEntry(user(1))]);
    await earlier.reread([user(1)]);
    clock.now = START + HOUR;
    const renewed = session(dispatch, clock);
    const sent = await renewed.reread([user(1)]);
    expect(lastReread(sent)).toContain("- dispatch://ACME-1 · todo · Raise ACME-7 to P1");
    expect(renewed.since).toEqual([iso(START + HOUR - FIRST_READ_LOOKBACK_MS)]);
  });

  // A process that resumes the session holds nothing in memory: it reads again at its first
  // request, and takes closed records since the last read its transcript records.
  test("a resumed process reads the records again, from the last read its transcript records", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const clock = { now: START };
    const ended = session(dispatch, clock, [messageEntry(user(1))]);
    await ended.reread([user(1)]);
    clock.now = START + HOUR;
    ended.branch.push(messageEntry(assistant(2)));
    const resumed = session(dispatch, clock, ended.branch);
    const calls = dispatch.calls.length;
    const sent = await resumed.reread([user(1), assistant(2)]);
    expect(dispatch.calls.length).toBeGreaterThan(calls);
    expect(resumed.since).toEqual([iso(START)]);
    expect(lastReread(sent)).toContain("- dispatch://ACME-1 · todo · Raise ACME-7 to P1");
    const recorded = ended.branch.filter(
      (entry) =>
        typeof entry === "object" &&
        entry !== null &&
        "customType" in entry &&
        entry.customType === REREAD_ENTRY
    );
    expect(recorded).toHaveLength(2);
  });

  test("a read that failed is shown as failed, and the next request reads the records again", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    dispatch.failWith(new Error("Dispatch did not answer"));
    const clock = { now: START };
    const s = session(dispatch, clock, [messageEntry(user(1))]);
    const failed = lastReread(await s.reread([user(1)]));
    expect(failed).toContain("could not be read from Dispatch: Dispatch did not answer");
    expect(failed).not.toContain("ACME-1");
    expect(s.memory.due).toBe(true);
    dispatch.failWith(undefined);
    s.branch.push(messageEntry(assistant(2)));
    const read = lastReread(await s.reread([user(1), assistant(2)]));
    expect(read).toContain("- dispatch://ACME-1 · todo · Raise ACME-7 to P1");
    expect(s.memory.due).toBe(false);
  });

  test("a cut conversion and a request while compacting carry nothing, and so does a side turn after that request", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const s = session(dispatch, { now: START }, [
      messageEntry(user(1)),
      messageEntry(assistant(2)),
    ]);
    expect(await s.reread([user(1)])).toBeUndefined();
    expect(await s.reread([user(1), assistant(2)], { compacting: true })).toBeUndefined();
    const side = [
      user(1),
      {
        role: "developer",
        attribution: "agent",
        content: [
          {
            type: "text",
            text: "Ephemeral side-channel turn; reuses current conversation context.",
          },
        ],
      },
      { role: "user", attribution: "agent", content: [{ type: "text", text: "a question" }] },
    ];
    expect(await s.reread(side)).toBeUndefined();
    expect(dispatch.calls).toEqual([]);
  });

  test("a message another handler added for the request alone anchors nothing, and the re-read is rebuilt after it", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const s = session(dispatch, { now: START }, [messageEntry(user(1))]);
    const answers = userTextMessage("[Dispatch: what people wrote to this session]");
    const first = await s.reread([user(1), answers]);
    const text = lastReread(first);
    expect(first).toEqual([user(1), answers, userTextMessage(text)]);
    s.branch.push(messageEntry(assistant(2)));
    expect(await s.reread([user(1), answers, assistant(2)])).toEqual([
      user(1),
      answers,
      userTextMessage(text),
      assistant(2),
    ]);
  });

  // The handoff repeats the re-reads the main loop sent, which it finds through the reducer.
  test("an existing re-read does not consult history, and the handoff reads nothing but the reducer", async () => {
    const reducer = controllerRecordsReducer((operation) => new Error(operation));
    for (const [messages, consults] of [
      [
        [{ ...user(1), attribution: "agent", content: [{ type: "text", text: HANDOFF_PROMPT }] }],
        1,
      ],
      [[userTextMessage(`${REREAD_MARKER}: already placed`)], 0],
    ] as const) {
      let consulted = 0;
      expect(
        await rereadRecords(
          {
            messages,
            history: () => {
              consulted += 1;
              return reducer.read(reducer.init(), START, messages);
            },
            compacting: false,
            read: async () => {
              throw new Error("this conversion read Dispatch");
            },
            record: () => {
              throw new Error("this conversion wrote a record");
            },
            project: PROJECT,
            now: () => START,
          },
          { text: undefined, due: true, readAt: undefined }
        )
      ).toBeUndefined();
      expect(consulted).toBe(consults);
    }
  });

  for (const restart of [false, true]) {
    test(`the first compacted request ${restart ? "after restart" : "in the same process"} uses the recorded cursor and rebuilds its new anchor`, async () => {
      const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
      const clock = { now: START };
      const previous = session(dispatch, clock, [messageEntry(user(1))]);
      await previous.reread([user(1)]);
      const reducer = controllerRecordsReducer((operation) => new Error(operation));
      const bounded = reducer.bound?.(foldReducer(reducer, [], previous.branch), START);
      const state: unknown = JSON.parse(JSON.stringify(bounded));
      if (!reducer.validate(state)) throw new Error("invalid persisted controller state");
      const kept = assistant(6);
      reducer.step(state, messageEntry(kept), { onPath: true });
      const summary = { role: "compactionSummary", timestamp: 5, summary: "earlier work" };
      const compacted = [summary, kept];
      clock.now += HOUR;
      const memory: RereadMemory = restart
        ? { text: undefined, due: true, readAt: undefined }
        : previous.memory;
      const since: string[] = [];
      const request = (messages: readonly unknown[]) =>
        rereadRecords(
          {
            messages,
            history: () => reducer.read(state, clock.now, messages),
            compacting: false,
            read: (from) => {
              since.push(from);
              return readOpenRecords(dispatch.client, PROJECT, from, { now: () => clock.now });
            },
            record: (customType, data) =>
              reducer.step(state, custom(customType, data), { onPath: true }),
            project: PROJECT,
            now: () => clock.now,
          },
          memory
        );
      const sent = await request(compacted);
      const text = lastReread(sent);
      expect(since).toEqual([iso(START)]);
      expect(sent).toEqual([...compacted, userTextMessage(text)]);
      expect(text).toContain("- dispatch://ACME-1 · todo · Raise ACME-7 to P1");
      const next = user(7);
      reducer.step(state, messageEntry(next), { onPath: true });
      expect(await request([...compacted, next])).toEqual([
        ...compacted,
        userTextMessage(text),
        next,
      ]);
      expect(since).toEqual([iso(START)]);
    });
  }

  // A side turn and the handoff go out over the conversation the main loop sent. A re-read that
  // loop placed is part of it: a request without it changes bytes from it on, and the provider
  // writes the whole conversation after it to its cache again (INFRA-9360).
  test("a side turn and the handoff carry the re-read sent where it went, and read and record nothing", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const s = session(dispatch, { now: START }, [messageEntry(user(1))]);
    const text = lastReread(await s.reread([user(1)]));
    s.branch.push(messageEntry(assistant(2)));
    const calls = dispatch.calls.length;
    const records = s.branch.length;
    const notice = {
      role: "developer",
      attribution: "agent",
      content: [
        { type: "text", text: "Ephemeral side-channel turn; reuses current conversation context." },
      ],
    };
    const question = {
      role: "user",
      attribution: "agent",
      content: [{ type: "text", text: "a question" }],
    };
    expect(await s.reread([user(1), assistant(2), notice, question])).toEqual([
      user(1),
      userTextMessage(text),
      assistant(2),
      notice,
      question,
    ]);
    const handoff = {
      role: "user",
      attribution: "agent",
      content: [
        {
          type: "text",
          text: "<critical>\nWrite a handoff document for another instance of yourself.\nThe handoff MUST be sufficient for seamless continuation without access to this conversation.\n</critical>",
        },
      ],
    };
    expect(await s.reread([user(1), assistant(2), handoff])).toEqual([
      user(1),
      userTextMessage(text),
      assistant(2),
      handoff,
    ]);
    // Oh My Pi's handoff runs while the session reads as compacting. A compaction that started
    // after the main loop's last request changes nothing that request sent.
    expect(await s.reread([user(1), assistant(2), handoff], { compacting: true })).toEqual([
      user(1),
      userTextMessage(text),
      assistant(2),
      handoff,
    ]);
    expect(dispatch.calls).toHaveLength(calls);
    expect(s.branch).toHaveLength(records);
  });

  test("a resumed session replays two re-reads before its due main request without consuming the due read", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const first = `${REREAD_MARKER}: first saved read`;
    const second = `${REREAD_MARKER}: second saved read`;
    const s = session(dispatch, { now: START }, [
      messageEntry(user(1)),
      custom(REREAD_ENTRY, { after: "user@1", text: first, readAt: iso(START - 2 * HOUR) }),
      messageEntry(assistant(2)),
      messageEntry(user(3)),
      custom(REREAD_ENTRY, { after: "user@3", text: second, readAt: iso(START - HOUR) }),
      messageEntry(assistant(4)),
    ]);
    const conversation = [user(1), assistant(2), user(3), assistant(4)];
    const expected = [
      user(1),
      userTextMessage(first),
      assistant(2),
      user(3),
      userTextMessage(second),
      assistant(4),
    ];
    const notice = {
      role: "developer",
      attribution: "agent",
      content: [
        { type: "text", text: "Ephemeral side-channel turn; reuses current conversation context." },
      ],
    };
    const question = {
      role: "user",
      attribution: "agent",
      content: [{ type: "text", text: "a question" }],
    };
    const handoff = {
      ...question,
      content: [
        {
          type: "text",
          text: "<critical>\nWrite a handoff document for another instance of yourself.",
        },
      ],
    };
    const records = s.branch.length;
    for (const own of [[notice, question], [handoff]]) {
      expect(await s.reread([...conversation, ...own])).toEqual([...expected, ...own]);
      expect(dispatch.calls).toEqual([]);
      expect(s.branch).toHaveLength(records);
      expect(s.memory).toEqual({ text: undefined, due: true, readAt: undefined });
    }
    const main = await s.reread(conversation);
    expect(main?.slice(0, expected.length)).toEqual(expected);
    expect(lastReread(main)).toContain("ACME-1");
    expect(dispatch.calls.length).toBeGreaterThan(0);
    expect(s.since).toEqual([iso(START - HOUR)]);
    expect(s.memory.due).toBe(false);
    expect(s.branch).toHaveLength(records + 1);
  });

  // A session resumed from its newest compaction holds the controller-records state its
  // compaction's record stored, and none of the entries before the cut. A side turn and the
  // handoff read that state as a full read does; where it cannot answer, it fences, and the host
  // loads the older entries and reads again rather than leave out a re-read a full read finds.
  test("a side turn and the handoff of a session resumed from its newest compaction carry what a full read finds", async () => {
    class Fence extends Error {}
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const clock = { now: START };
    const previous = session(dispatch, clock, [messageEntry(user(1))]);
    const old = lastReread(await previous.reread([user(1)]));
    previous.branch.push(messageEntry(assistant(2)));
    const reducer = controllerRecordsReducer((operation) => new Fence(operation));
    const state: unknown = JSON.parse(
      JSON.stringify(reducer.bound?.(foldReducer(reducer, [], previous.branch), START))
    );
    if (!reducer.validate(state)) throw new Error("invalid persisted controller state");
    const branch = [...previous.branch];
    const write = (entry: HostEntry) => {
      branch.push(entry);
      reducer.step(state, entry, { onPath: true });
    };
    const full = (messages: readonly unknown[]) =>
      reducer.read(foldReducer(reducer, [], branch), clock.now, messages);
    let loads = 0;
    const resumed = (messages: readonly unknown[]) => {
      try {
        return reducer.read(state, clock.now, messages);
      } catch (error) {
        if (!(error instanceof Fence)) throw error;
        loads += 1;
        return full(messages);
      }
    };
    const request = (messages: readonly unknown[], memory: RereadMemory, history: typeof full) =>
      rereadRecords(
        {
          messages,
          history: () => history(messages),
          compacting: false,
          read: (from) => readOpenRecords(dispatch.client, PROJECT, from, { now: () => clock.now }),
          record: (customType, data) => write(custom(customType, data)),
          project: PROJECT,
          now: () => clock.now,
        },
        memory
      );
    const kept = assistant(6);
    write(messageEntry(kept));
    const summary = { role: "compactionSummary", timestamp: 5, summary: "earlier work" };
    clock.now += HOUR;
    const memory = previous.memory;
    const main = await request([summary, kept], memory, resumed);
    const text = lastReread(main);
    expect(main).toEqual([summary, kept, userTextMessage(text)]);
    const reply = assistant(7);
    write(messageEntry(reply));
    const notice = {
      role: "developer",
      attribution: "agent",
      content: [
        { type: "text", text: "Ephemeral side-channel turn; reuses current conversation context." },
      ],
    };
    const question = {
      role: "user",
      attribution: "agent",
      content: [{ type: "text", text: "a question" }],
    };
    const handoff = { ...question, content: [{ type: "text", text: HANDOFF_PROMPT }] };
    const calls = dispatch.calls.length;
    const written = branch.length;
    for (const own of [[notice, question], [handoff]]) {
      const messages = [summary, kept, reply, ...own];
      expect(resumed(messages)).toEqual(full(messages));
      const sent = await request(messages, memory, resumed);
      expect(sent).toEqual([summary, kept, userTextMessage(text), reply, ...own]);
      expect(await request(messages, { ...memory }, full)).toEqual(sent);
    }
    expect(loads).toBe(0);
    // Negative control: a conversation that still holds a message from before the cut fences.
    const before = [user(1), assistant(2), notice, question];
    expect(() => reducer.read(state, clock.now, before)).toThrow(Fence);
    expect(await request(before, memory, resumed)).toEqual([
      user(1),
      userTextMessage(old),
      assistant(2),
      notice,
      question,
    ]);
    expect(loads).toBe(1);
    expect(dispatch.calls).toHaveLength(calls);
    expect(branch).toHaveLength(written);
  });
});

// A controller session runs both plugins' `context` handlers on each request, in either order: the
// envoy plugin's answers list and this re-read. A side turn and the handoff repeat what the main
// loop's last request carried from both, in its order, and read and record nothing (INFRA-9360).
describe("the re-read beside the envoy plugin's answers list", () => {
  const TAKE_NOW = Date.parse("2026-10-27T12:00:00.000Z");
  const controllerRecords = controllerRecordsReducer((operation) => new Error(operation));
  const comment: SessionAnswer = {
    ...ITEM,
    kind: "comment",
    relation: "replied_in_a_comment_thread",
    id: "comment-1",
    at: "2026-10-27T10:30:00.000Z",
    text: "Ship it.",
  };
  const answered = (): CarriedAnswers => {
    const options = { now: TAKE_NOW };
    const rendered = renderSessionAnswers([comment], options);
    return {
      text: rendered.text,
      ...sessionAnswersWindow([comment], TAKE_NOW),
      answered: true,
      omittedAtCut: false,
      snapshot: { items: [comment], options, shown: rendered.shown },
    };
  };
  const reply = {
    role: "assistant",
    content: [{ type: "text", text: "Fixed." }],
    stopReason: "stop",
    timestamp: 4,
  };
  const notice = {
    role: "developer",
    attribution: "agent",
    content: [
      { type: "text", text: "Ephemeral side-channel turn; reuses current conversation context." },
    ],
    timestamp: 10,
  };
  const question = {
    role: "user",
    attribution: "agent",
    content: [{ type: "text", text: "<btw>\nQuestion:\nWhat is up?\n</btw>" }],
    timestamp: 11,
  };
  const handoff = {
    role: "user",
    attribution: "agent",
    content: [
      {
        type: "text",
        text: "<critical>\nWrite a handoff document for another instance of yourself.\nThe handoff MUST be sufficient for seamless continuation without access to this conversation.\n</critical>",
      },
    ],
    timestamp: 12,
  };

  test.each([
    ["envoy", "legion"],
    ["legion", "envoy"],
  ])(
    "a side turn and the handoff repeat both handlers' messages in the main order: %s then %s",
    async (first, second) => {
      const session = {};
      const branch: unknown[] = [...branchOf(ask)()];
      const memory: RereadMemory = { text: undefined, due: true, readAt: undefined };
      let answersReads = 0;
      let recordsReads = 0;
      const apply = async (input: unknown[]) => {
        let messages = input;
        for (const name of [first, second]) {
          const output =
            name === "envoy"
              ? await withSessionAnswers(
                  messages,
                  requestOf(
                    async () => {
                      answersReads += 1;
                      return answered();
                    },
                    () => branch,
                    session
                  )
                )
              : await rereadRecords(
                  {
                    messages,
                    history: () =>
                      controllerRecords.read(
                        foldReducer(
                          controllerRecords,
                          [],
                          [
                            ...branch,
                            ...recordedFor(session).map((data, index) =>
                              answersSentEntry(data, `answers-${index}`)
                            ),
                          ]
                        ),
                        TAKE_NOW,
                        messages
                      ),
                    compacting: false,
                    project: PROJECT,
                    now: () => TAKE_NOW,
                    read: async (since: string) => {
                      recordsReads += 1;
                      return {
                        kind: "read" as const,
                        at: "2026-10-27T12:00:00.000Z",
                        since,
                        open: [],
                        closed: [],
                      };
                    },
                    record: (customType: string, data: unknown) =>
                      branch.push({ type: "custom", customType, data }),
                  },
                  memory
                );
          messages = output ?? messages;
        }
        return messages;
      };
      const main = await apply([skill, ask]);
      expect(main).toHaveLength(4);
      expect(answersReads).toBe(1);
      expect(recordsReads).toBe(1);
      const records = recordedFor(session).length + branch.length;
      for (const own of [[notice, question], [handoff]]) {
        expect(await apply([skill, ask, reply, ...own])).toEqual([...main, reply, ...own]);
        expect(answersReads).toBe(1);
        expect(recordsReads).toBe(1);
        expect(recordedFor(session).length + branch.length).toBe(records);
      }
    }
  );
});
