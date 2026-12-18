import { describe, expect, test } from "bun:test";
import { HANDOFF_PROMPT, userTextMessage } from "@legion/pi-shared/context-request";
import {
  FIRST_READ_LOOKBACK_MS,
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

/** An issue of the project, with the session that filed it, its asks and its messages. */
interface FakeIssue {
  readonly key: string;
  readonly title: string;
  status: string;
  labels: string[];
  closed_at: string | null;
  readonly created_by: string;
  readonly asks: FakeAsk[];
  readonly messages: { readonly created_at: string; readonly body: string }[];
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
  };
}

/** A Dispatch holding one project's issues in memory, answering the routes the re-read reads as
 *  the server does, and recording each read. */
function fakeDispatch(issues: FakeIssue[]) {
  const calls: string[] = [];
  let failWith: Error | undefined;
  let failAsksOf: string | undefined;
  let hang = false;
  const client: RecordsClient = {
    async readRoute(path) {
      calls.push(path);
      if (hang) return new Promise(() => undefined);
      if (failWith !== undefined) throw failWith;
      const url = new URL(path, "http://dispatch.test");
      if (url.pathname === "/api/v1/issues") {
        const since = url.searchParams.get("closed_since");
        const rows = issues.filter(
          (each) =>
            each.key.startsWith(`${url.searchParams.get("project")}-`) &&
            each.labels.includes(url.searchParams.get("label") ?? "") &&
            (url.searchParams.get("open") === "true"
              ? each.closed_at === null
              : since !== null &&
                each.closed_at !== null &&
                Date.parse(each.closed_at) >= Date.parse(since))
        );
        return { payload: rows.map(({ asks: _a, messages: _m, ...row }) => row) };
      }
      const [, key, part] =
        /^\/api\/v1\/issues\/([^/]+)\/(asks|messages)$/.exec(url.pathname) ?? [];
      const found = issues.find((each) => each.key === key);
      if (found === undefined) throw new Error(`no route for GET ${path}`);
      if (part === "asks") {
        if (failAsksOf === key) throw new Error("the asks read timed out");
        return { payload: found.asks };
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
  const memory: RereadMemory = { text: undefined, due: true, readAt: undefined };
  const since: string[] = [];
  const reread = (
    sent: readonly unknown[],
    options: { readonly compacting?: boolean; readonly registered?: boolean } = {}
  ) =>
    rereadRecords(
      {
        messages: sent,
        branch,
        compacting: options.compacting ?? false,
        registered: options.registered ?? true,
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

  test("a side turn, a cut conversion and a request while compacting in a session that recorded no re-read carry nothing and read nothing", async () => {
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

  test("a side turn, the handoff, a cut conversion and a request while compacting carry each re-read message sent where it went, and read and record nothing", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const clock = { now: START };
    const s = session(dispatch, clock, [messageEntry(user(1))]);
    const reread = userTextMessage(lastReread(await s.reread([user(1)])));
    s.branch.push(messageEntry(assistant(2)), messageEntry(user(3)), messageEntry(assistant(4)));
    // A main-loop request now would read again and add a re-read of the new time.
    s.memory.due = true;
    clock.now = START + HOUR;
    const calls = dispatch.calls.length;
    const entries = s.branch.length;
    const conversation = [user(1), assistant(2), user(3), assistant(4)];
    const kept = [user(1), reread, assistant(2), user(3), assistant(4)];
    const side = [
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
    const handoff = {
      role: "user",
      attribution: "agent",
      timestamp: 5,
      content: [{ type: "text", text: `${HANDOFF_PROMPT}\nKeep it short.` }],
    };
    expect(await s.reread([...conversation, ...side])).toEqual([...kept, ...side]);
    expect(await s.reread([...conversation, handoff])).toEqual([...kept, handoff]);
    expect(await s.reread([user(1), assistant(2)])).toEqual([user(1), reread, assistant(2)]);
    expect(await s.reread(conversation, { compacting: true })).toEqual(kept);
    expect(dispatch.calls).toHaveLength(calls);
    expect(s.branch).toHaveLength(entries);
  });

  // A resumed controller's process can make a request before the daemon answers its registration:
  // a person's BTW from Dispatch runs a side turn then.
  test("a request before the session's registration carries each re-read message sent where it went, and reads and records nothing", async () => {
    const dispatch = fakeDispatch([issue("ACME-1", "Raise ACME-7 to P1", "ses_old")]);
    const clock = { now: START };
    const ended = session(dispatch, clock, [messageEntry(user(1))]);
    const reread = userTextMessage(lastReread(await ended.reread([user(1)])));
    ended.branch.push(messageEntry(assistant(2)), messageEntry(user(3)));
    clock.now = START + HOUR;
    const resumed = session(dispatch, clock, ended.branch);
    const calls = dispatch.calls.length;
    const entries = ended.branch.length;
    const conversation = [user(1), assistant(2), user(3)];
    expect(await resumed.reread(conversation, { registered: false })).toEqual([
      user(1),
      reread,
      assistant(2),
      user(3),
    ]);
    const unrecorded = session(dispatch, clock, [messageEntry(user(1))]);
    expect(await unrecorded.reread([user(1)], { registered: false })).toBeUndefined();
    expect(dispatch.calls).toHaveLength(calls);
    expect(ended.branch).toHaveLength(entries);
    expect(unrecorded.branch).toHaveLength(1);
    // The read stays due, so the first request after the registration reads the records.
    expect(resumed.memory.due).toBe(true);
    await resumed.reread(conversation);
    expect(dispatch.calls.length).toBeGreaterThan(calls);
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
});
