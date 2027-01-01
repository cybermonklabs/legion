import { describe, expect, test } from "bun:test";
import type {
  RecordReminderResult,
  SessionCheckIn,
  SessionCheckIns,
} from "@legion/envoy-client/dispatch-http";
import { type CheckInDispatch, type CheckInHost, CheckInTimer } from "./check-in-timer";

const SESSION = "01a01111-2222-7333-4444-555555555555";
const NEXT_SESSION = "01a06666-7777-7888-9999-aaaaaaaaaaaa";
const ISSUE = "ABC-1";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const START = Date.parse("2031-03-01T09:00:00.000Z");
const PROMPT =
  "What merged or reached production since the last check-in? Give links. How did the critical path move? What stands in the way of the next step, and what do you do about it? What do you need, and from whom?";
const NEW_PROMPT = "Which tests still fail, and what do you do about them?";

function iso(ms: number): string {
  return new Date(ms).toISOString();
}

interface StoredIssue {
  prompt: string;
  hours: SessionCheckIn["interval_hours"];
  open: boolean;
}

interface StoredCheckIn {
  readonly id: string;
  readonly issueKey: string;
  readonly threadId: string;
  session: string;
  state: "active" | "paused" | "removed";
  anchor: number;
}

interface StoredReminder {
  readonly checkInId: string;
  readonly session: string;
  readonly dueAt: number;
  readonly recordedAt: number;
  readonly text: string;
}

function threadUrl(checkIn: StoredCheckIn): string {
  return `dispatch://${checkIn.issueKey}/comment/${checkIn.threadId}`;
}

class NoRoute extends Error {}

const unrouted = (error: unknown): boolean => error instanceof NoRoute;

class StandInDispatch {
  now = START;
  readonly issues = new Map<string, StoredIssue>();
  readonly checkIns = new Map<string, StoredCheckIn>();
  readonly reminders: StoredReminder[] = [];
  readonly calls: string[] = [];
  readonly attemptedDueTimes: string[] = [];
  readonly attemptedKeys: (string | undefined)[] = [];
  failLists = 0;
  failRecords = 0;
  loseRecordAnswers = 0;
  recordClockLag = 0;
  loseKeptAnswers = false;
  recordsInFlight = 0;
  noRoutes = false;
  noRecordRoute = false;
  afterList: (() => void | Promise<void>) | undefined;
  afterRecord:
    | ((answer: RecordReminderResult, signal: AbortSignal) => RecordReminderResult)
    | undefined;
  listedDueTime: string | undefined;
  readonly #recorded = new Map<string, Extract<RecordReminderResult, { kind: "recorded" }>>();
  readonly #answersByKey = new Map<string, RecordReminderResult>();
  #held: (() => void)[] | undefined;

  issue(key: string, hours: StoredIssue["hours"]): StoredIssue {
    const issue = { prompt: PROMPT, hours, open: true };
    this.issues.set(key, issue);
    return issue;
  }

  turnOn(session: string, issueKey = ISSUE): StoredCheckIn {
    const n = String(this.checkIns.size + 1).padStart(12, "0");
    const checkIn: StoredCheckIn = {
      id: `c1d2e3f4-0000-4000-8000-${n}`,
      issueKey,
      threadId: `5a660655-04ad-4ce0-8a9b-${n}`,
      session,
      state: "active",
      anchor: this.now,
    };
    this.checkIns.set(checkIn.id, checkIn);
    return checkIn;
  }

  holdRecords(): void {
    this.#held = [];
  }

  releaseRecords(): void {
    const held = this.#held ?? [];
    this.#held = undefined;
    for (const answer of held) answer();
  }

  client(): CheckInDispatch {
    return {
      list: async (asked) => {
        await Promise.resolve();
        this.calls.push(`list ${asked}`);
        if (this.noRoutes) throw new NoRoute("unknown query key check_in");
        if (this.failLists > 0) {
          this.failLists -= 1;
          throw new Error("Dispatch is unreachable");
        }
        const answer = this.#list(asked);
        await this.afterList?.();
        return answer;
      },
      record: async (as, issueKey, id, dueAt, key, signal) => {
        await Promise.resolve();
        this.calls.push(`record ${id} as ${as}`);
        this.attemptedDueTimes.push(dueAt ?? "");
        const requestKey = typeof key === "string" ? key : undefined;
        this.attemptedKeys.push(requestKey);
        if (this.noRoutes || this.noRecordRoute) {
          throw new NoRoute("the issue does not have a check_in member");
        }
        if (this.failRecords > 0) {
          this.failRecords -= 1;
          throw new Error("Dispatch is unreachable");
        }
        if (this.recordsInFlight > 0) {
          this.recordsInFlight -= 1;
          return { kind: "in_flight" };
        }
        if (this.checkIns.get(id)?.issueKey !== issueKey) {
          return { kind: "refused", code: "CHECK_IN_NOT_FOUND" };
        }
        const saved = requestKey === undefined ? undefined : this.#answersByKey.get(requestKey);
        const answer = saved ?? this.recordAs(as, id, dueAt);
        if (
          (answer.kind === "not_due" || answer.kind === "refused") &&
          requestKey !== undefined &&
          saved === undefined
        ) {
          this.#answersByKey.set(requestKey, answer);
        }
        if (answer.kind === "recorded") {
          if (requestKey !== undefined && saved === undefined) {
            if (!this.loseKeptAnswers) this.#answersByKey.set(requestKey, answer);
            else if (!answer.reminder.repeated) {
              this.#answersByKey.set(requestKey, { kind: "answer_lost" });
            }
          }
          if (this.loseRecordAnswers > 0) {
            this.loseRecordAnswers -= 1;
            throw new Error("Dispatch's record answer was lost");
          }
        }
        const held = this.#held;
        if (held !== undefined) await new Promise<void>((resolve) => held.push(resolve));
        return this.afterRecord?.(answer, signal) ?? answer;
      },
    };
  }

  records(): string[] {
    return this.calls.filter((call) => call.startsWith("record "));
  }

  lists(): string[] {
    return this.calls.filter((call) => call.startsWith("list "));
  }

  #issueOf(checkIn: StoredCheckIn): StoredIssue {
    const issue = this.issues.get(checkIn.issueKey);
    if (issue === undefined) throw new Error(`no issue ${checkIn.issueKey}`);
    return issue;
  }

  #list(session: string): SessionCheckIns {
    const checkIns: SessionCheckIn[] = [];
    for (const checkIn of this.checkIns.values()) {
      if (checkIn.session !== session || checkIn.state === "removed") continue;
      const issue = this.#issueOf(checkIn);
      const active = checkIn.state === "active" && issue.open;
      checkIns.push({
        id: checkIn.id,
        issue_key: checkIn.issueKey,
        thread_id: checkIn.threadId,
        owner: "owner@example.com",
        session_id: session,
        session_title: "",
        state: checkIn.state,
        mark: { kind: "not_reminded", since: null },
        now: iso(this.now),
        interval_hours: issue.hours,
        prompt: issue.prompt,
        next_due_at: active
          ? (this.listedDueTime ?? iso(checkIn.anchor + issue.hours * HOUR))
          : null,
      });
    }
    return { check_ins: checkIns };
  }

  recordAs(session: string, id: string, askedFor?: string): RecordReminderResult {
    const checkIn = this.checkIns.get(id);
    if (checkIn === undefined || checkIn.session !== session) {
      return { kind: "refused", code: "CHECK_IN_OTHER_SESSION" };
    }
    if (checkIn.state === "removed") return { kind: "refused", code: "CHECK_IN_REMOVED" };
    const issue = this.#issueOf(checkIn);
    if (!issue.open) return { kind: "refused", code: "ISSUE_CLOSED" };
    if (checkIn.state === "paused") return { kind: "refused", code: "CHECK_IN_PAUSED" };
    const dueAt = checkIn.anchor + issue.hours * HOUR;
    const latest = this.#recorded.get(id);
    if (askedFor !== undefined && latest?.reminder.due_at === askedFor) {
      return {
        ...latest,
        reminder: { ...latest.reminder, repeated: true },
        next_due_at: iso(dueAt),
        now: iso(this.now),
      };
    }
    const now = this.now - this.recordClockLag;
    if (now < dueAt || (askedFor !== undefined && askedFor !== iso(dueAt))) {
      return { kind: "not_due", due_at: iso(dueAt), now: iso(now) };
    }
    this.reminders.push({
      checkInId: id,
      session,
      dueAt,
      recordedAt: this.now,
      text: issue.prompt,
    });
    checkIn.anchor = this.now;
    const answer = {
      kind: "recorded",
      reminder: {
        id: `7e3a0000-0000-4000-8000-${String(this.reminders.length).padStart(12, "0")}`,
        due_at: iso(dueAt),
        recorded_at: iso(this.now),
        message: messageOf(checkIn, issue.prompt),
        repeated: false,
      },
      next_due_at: iso(this.now + issue.hours * HOUR),
      now: iso(this.now),
    } as const;
    this.#recorded.set(id, answer);
    return answer;
  }
}

async function settle(): Promise<void> {
  await new Promise<void>((resolve) => setImmediate(resolve));
}

class StandInClock {
  readonly pending = new Map<number, { at: number; run: () => void }>();
  readonly #dispatch: StandInDispatch;
  #next = 0;

  constructor(dispatch: StandInDispatch) {
    this.#dispatch = dispatch;
  }

  host(): { given: string[]; host: CheckInHost } {
    const given: string[] = [];
    return {
      given,
      host: {
        give: async (text) => {
          given.push(text);
        },
        setTimeout: (run, ms) => {
          this.#next += 1;
          this.pending.set(this.#next, { at: this.#dispatch.now + ms, run });
          return this.#next;
        },
        clearTimeout: (handle) => {
          this.pending.delete(handle as number);
        },
      },
    };
  }

  async advance(ms: number): Promise<void> {
    const end = this.#dispatch.now + ms;
    for (;;) {
      await settle();
      let at = Number.POSITIVE_INFINITY;
      for (const timer of this.pending.values()) at = Math.min(at, timer.at);
      if (at > end) break;
      this.#dispatch.now = Math.max(this.#dispatch.now, at);
      for (const [handle, timer] of [...this.pending]) {
        if (timer.at !== at) continue;
        this.pending.delete(handle);
        timer.run();
      }
    }
    this.#dispatch.now = end;
    await settle();
  }
}

function rig(hours: StoredIssue["hours"]) {
  const dispatch = new StandInDispatch();
  const issue = dispatch.issue(ISSUE, hours);
  const clock = new StandInClock(dispatch);
  const logged: string[] = [];
  const informed: string[] = [];
  function timer(session: () => string | undefined = () => SESSION) {
    const { given, host } = clock.host();
    const log = (line: string) => logged.push(line);
    const info = (line: string) => informed.push(line);
    return {
      given,
      timer: new CheckInTimer({ dispatch: dispatch.client(), host, session, log, info, unrouted }),
    };
  }
  return { dispatch, issue, clock, timer, logged, informed };
}

function messageOf(checkIn: StoredCheckIn, text: string): string {
  return `Check-in for the thread ${threadUrl(checkIn)}. Answer in that thread: dispatch comment --issue ${checkIn.issueKey} --reply-to ${checkIn.threadId} --body '<your answer>'\n\n${text}`;
}

describe("CheckInTimer", () => {
  test("a session that starts after three due times records and gives one reminder", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    dispatch.now += 3.5 * HOUR;
    const one = timer();
    await one.timer.start();
    await clock.advance(0);

    expect(dispatch.reminders.map((r) => r.recordedAt)).toEqual([START + 3.5 * HOUR]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    const listed = await dispatch.client().list(SESSION);
    expect(listed.check_ins[0]?.next_due_at).toBe(iso(START + 4.5 * HOUR));
    await clock.advance(HOUR - 1);
    expect(one.given).toHaveLength(1);
    await clock.advance(1);
    expect(one.given).toHaveLength(2);
  });

  test("each reminder handed over is logged at info with its check-in, due time and session", async () => {
    const { dispatch, clock, timer, informed, logged } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    await clock.advance(HOUR);

    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    expect(informed).toEqual([
      `check-in timer: gave the reminder of check-in ${checkIn.id} due at ${iso(START + HOUR)} to session ${SESSION}`,
    ]);
    expect(logged).toEqual([]);
  });

  test("a prompt changed with no notice reaches the agent at the next due time", async () => {
    const { dispatch, issue, clock, timer } = rig(2);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    await clock.advance(HOUR);
    issue.prompt = NEW_PROMPT;

    await clock.advance(HOUR - 1);
    expect(one.given).toEqual([]);
    await clock.advance(1);
    expect(one.given).toEqual([messageOf(checkIn, NEW_PROMPT)]);
  });

  test("the host gets the text of the record's answer, not the prompt of the list", async () => {
    const { dispatch, issue, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.now >= START + HOUR) issue.prompt = NEW_PROMPT;
    };

    await clock.advance(HOUR);
    expect(dispatch.reminders.map((r) => r.text)).toEqual([NEW_PROMPT]);
    expect(one.given).toEqual([messageOf(checkIn, NEW_PROMPT)]);
  });

  test("a notice of a new check-in schedules it", async () => {
    const { dispatch, clock, timer } = rig(1);
    const one = timer();
    await one.timer.start();
    await clock.advance(10 * MINUTE);
    const checkIn = dispatch.turnOn(SESSION);
    one.timer.onNotice("check_in.changed");

    await clock.advance(HOUR - 1);
    expect(one.given).toEqual([]);
    await clock.advance(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a notice of another type lists nothing", async () => {
    const { dispatch, clock, timer } = rig(1);
    const one = timer();
    await one.timer.start();
    dispatch.turnOn(SESSION);
    one.timer.onNotice("comment.created");

    await clock.advance(2 * HOUR);
    expect(dispatch.calls).toEqual([`list ${SESSION}`]);
    expect(one.given).toEqual([]);
  });

  test("a lost notice is made good by the next connection", async () => {
    const { dispatch, clock, timer } = rig(1);
    const one = timer();
    await one.timer.start();
    await clock.advance(10 * MINUTE);
    const checkIn = dispatch.turnOn(SESSION);
    one.timer.onConnection();

    await clock.advance(HOUR - 1);
    expect(one.given).toEqual([]);
    await clock.advance(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a check-in moved with no notice is picked up at the old id's due time", async () => {
    const { dispatch, clock, timer } = rig(1);
    const old = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    await clock.advance(10 * MINUTE);
    old.state = "removed";
    const moved = dispatch.turnOn(SESSION);
    await clock.advance(50 * MINUTE);
    expect(dispatch.lists()).toHaveLength(2);
    await clock.advance(10 * MINUTE);
    expect(one.given).toEqual([messageOf(moved, PROMPT)]);
  });

  test("only the process that records a reminder delivers it when two processes share a session", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const first = timer();
    const second = timer();
    await first.timer.start();
    await second.timer.start();

    const [armed] = clock.pending;
    if (armed === undefined) throw new Error("the first timer was not armed");
    const [handle, wait] = armed;
    clock.pending.delete(handle);
    dispatch.now = wait.at;
    wait.run();
    await settle();
    expect(dispatch.reminders).toHaveLength(1);
    expect(second.given).toEqual([]);

    await clock.advance(0);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR), iso(START + HOUR)]);
    expect(dispatch.records()).toHaveLength(2);
    expect(dispatch.reminders).toHaveLength(1);
    expect(first.given).toEqual([messageOf(checkIn, PROMPT)]);
    expect(second.given).toEqual([]);
    const [firstKey, secondKey] = dispatch.attemptedKeys;
    expect(firstKey).toEqual(expect.any(String));
    expect(secondKey).toEqual(expect.any(String));
    expect(secondKey).not.toBe(firstKey);
  });

  test.each([false, true])(
    "only one process delivers after both lose their first answer (kept answers lost: %s)",
    async (loseKeptAnswers) => {
      const { dispatch, clock, timer } = rig(1);
      const checkIn = dispatch.turnOn(SESSION);
      const first = timer();
      const second = timer();
      await first.timer.start();
      await second.timer.start();
      dispatch.loseRecordAnswers = 2;
      dispatch.loseKeptAnswers = loseKeptAnswers;

      await clock.advance(HOUR);
      expect(dispatch.reminders).toHaveLength(1);
      expect([...first.given, ...second.given]).toEqual([]);
      const [firstKey, secondKey] = dispatch.attemptedKeys;
      if (firstKey === undefined || secondKey === undefined) {
        throw new Error("both reminder attempts must carry request keys");
      }
      await clock.advance(MINUTE);

      expect(dispatch.reminders).toHaveLength(1);
      expect([...first.given, ...second.given]).toEqual([messageOf(checkIn, PROMPT)]);
      expect(dispatch.attemptedKeys.filter((key) => key !== undefined)).toEqual([
        firstKey,
        secondKey,
        firstKey,
        secondKey,
      ]);
      expect(dispatch.attemptedKeys.filter((key) => key === undefined)).toHaveLength(
        loseKeptAnswers ? 1 : 0
      );
      expect(dispatch.attemptedDueTimes).toEqual(
        Array.from({ length: loseKeptAnswers ? 5 : 4 }, () => iso(START + HOUR))
      );
    }
  );

  test("a proved write with no kept answer is recovered once without its key", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.loseRecordAnswers = 1;
    dispatch.loseKeptAnswers = true;

    await clock.advance(HOUR);
    expect(one.given).toEqual([]);
    const [key] = dispatch.attemptedKeys;
    await clock.advance(MINUTE);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    expect(dispatch.reminders).toHaveLength(1);
    expect(dispatch.attemptedKeys).toEqual([key, key, undefined]);
    expect(dispatch.attemptedDueTimes).toEqual([
      iso(START + HOUR),
      iso(START + HOUR),
      iso(START + HOUR),
    ]);
  });

  test("a failed unkeyed recovery retries after a minute and gives the original reminder once", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.loseRecordAnswers = 1;
    dispatch.loseKeptAnswers = true;
    dispatch.afterRecord = (answer) => {
      if (answer.kind === "answer_lost") {
        dispatch.failRecords = 1;
        dispatch.afterRecord = undefined;
      }
      return answer;
    };

    await clock.advance(HOUR + MINUTE);
    const [key] = dispatch.attemptedKeys;
    expect(key).toEqual(expect.any(String));
    expect(dispatch.attemptedKeys).toEqual([key, key, undefined]);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([]);

    await clock.advance(MINUTE - 1);
    expect(dispatch.attemptedKeys).toEqual([key, key, undefined]);
    await clock.advance(1);
    expect(dispatch.attemptedKeys).toEqual([key, key, undefined, key, undefined]);
    expect(dispatch.attemptedDueTimes).toEqual(Array(5).fill(iso(START + HOUR)));
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a missing kept answer without ownership refreshes the schedule and gives nothing", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      expect(dispatch.recordAs(SESSION, checkIn.id).kind).toBe("recorded");
    };
    dispatch.afterRecord = (answer) => {
      dispatch.afterRecord = undefined;
      expect(answer).toMatchObject({ kind: "recorded", reminder: { repeated: true } });
      return { kind: "answer_unavailable" };
    };

    await clock.advance(HOUR);
    expect(one.given).toEqual([]);
    expect(dispatch.attemptedKeys).toEqual([expect.any(String)]);

    await clock.advance(HOUR);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR), iso(START + 2 * HOUR)]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("an in-flight write waits and retries with its original key", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.recordsInFlight = 1;

    await clock.advance(HOUR);
    const [key] = dispatch.attemptedKeys;
    expect(key).toEqual(expect.any(String));
    expect(one.given).toEqual([]);
    await clock.advance(MINUTE - 1);
    expect(dispatch.attemptedKeys).toEqual([key]);
    await clock.advance(1);
    expect(dispatch.attemptedKeys).toEqual([key, key]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a reconnect during the due-time read keeps the due time but skips another process's reminder", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();

    const reply = Promise.withResolvers<void>();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      return reply.promise;
    };
    await clock.advance(HOUR);
    expect(dispatch.lists()).toHaveLength(2);
    expect(dispatch.recordAs(SESSION, checkIn.id).kind).toBe("recorded");
    one.timer.onConnection();
    await clock.advance(0);
    expect(dispatch.lists()).toHaveLength(3);

    reply.resolve();
    await clock.advance(0);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR)]);
    expect(one.given).toEqual([]);
  });

  test("an old due-time read that saw a pause cannot discard the resumed schedule", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();

    checkIn.state = "paused";
    const delayed = Promise.withResolvers<void>();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      return delayed.promise;
    };
    await clock.advance(HOUR);
    expect(dispatch.lists()).toHaveLength(2);

    checkIn.state = "active";
    checkIn.anchor = dispatch.now;
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    delayed.resolve();
    await clock.advance(0);
    expect(dispatch.records()).toEqual([]);

    await clock.advance(HOUR);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a stale list cannot replay a past delivery after the timer moves to the next due time", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    await clock.advance(2 * HOUR);
    const message = messageOf(checkIn, PROMPT);
    expect(one.given).toEqual([message, message]);

    dispatch.listedDueTime = iso(START + HOUR);
    one.timer.onConnection();
    await clock.advance(0);
    expect(dispatch.attemptedDueTimes).toEqual([
      iso(START + HOUR),
      iso(START + 2 * HOUR),
      iso(START + HOUR),
    ]);
    const [oldKey, , retry] = dispatch.attemptedKeys;
    expect(retry).toEqual(expect.any(String));
    expect(retry).not.toBe(oldKey);
    expect(dispatch.reminders).toHaveLength(2);
    expect(one.given).toEqual([message, message]);
  });

  test("a cached assignment refusal needs a new key when the same due time returns", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      checkIn.session = NEXT_SESSION;
    };

    await clock.advance(HOUR);
    const [refusedKey] = dispatch.attemptedKeys;
    expect(refusedKey).toEqual(expect.any(String));
    expect(one.given).toEqual([]);
    expect(dispatch.reminders).toHaveLength(0);

    checkIn.session = SESSION;
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    const [, nextKey] = dispatch.attemptedKeys;
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR), iso(START + HOUR)]);
    expect(nextKey).toEqual(expect.any(String));
    expect(nextKey).not.toBe(refusedKey);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a first assignment refusal still lets the timer remind at the next due time", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      checkIn.session = NEXT_SESSION;
    };
    dispatch.holdRecords();

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(dispatch.reminders).toEqual([]);
    expect(dispatch.recordAs(NEXT_SESSION, checkIn.id).kind).toBe("recorded");
    checkIn.session = SESSION;
    dispatch.releaseRecords();

    await clock.advance(HOUR - 1);
    expect(one.given).toEqual([]);
    await clock.advance(1);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR), iso(START + 2 * HOUR)]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a kept assignment refusal after an aborted PATCH refreshes the handed-back check-in", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      checkIn.session = NEXT_SESSION;
    };
    let canceledReply: { answer: RecordReminderResult; aborted: boolean } | undefined;
    dispatch.afterRecord = (answer, signal) => {
      dispatch.afterRecord = undefined;
      canceledReply = { answer, aborted: signal.aborted };
      signal.throwIfAborted();
      return answer;
    };
    dispatch.holdRecords();
    await clock.advance(HOUR);
    const [key] = dispatch.attemptedKeys;
    expect(key).toEqual(expect.any(String));

    one.timer.onNotice("check_in.changed", checkIn.id);
    dispatch.releaseRecords();
    await clock.advance(0);
    expect(canceledReply).toEqual({
      answer: { kind: "refused", code: "CHECK_IN_OTHER_SESSION" },
      aborted: true,
    });
    expect(one.given).toEqual([]);

    checkIn.session = SESSION;
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    expect(dispatch.attemptedKeys).toEqual([key, key, expect.any(String)]);
    expect(dispatch.attemptedKeys[2]).not.toBe(key);
    expect(dispatch.attemptedDueTimes).toEqual(Array(3).fill(iso(START + HOUR)));
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a not_due answer waits for the due time that Dispatch names", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.now === START + HOUR) checkIn.anchor += 10 * MINUTE;
    };

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(one.given).toEqual([]);
    await clock.advance(10 * MINUTE - 1);
    expect(dispatch.records()).toHaveLength(1);
    await clock.advance(1);
    expect(dispatch.records()).toHaveLength(2);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a kept not_due refusal requires a fresh key even when the due time is the same", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.recordClockLag = MINUTE;

    await clock.advance(HOUR);
    const [firstKey] = dispatch.attemptedKeys;
    expect(firstKey).toEqual(expect.any(String));
    expect(one.given).toEqual([]);
    dispatch.recordClockLag = 0;

    await clock.advance(MINUTE - 1);
    expect(dispatch.attemptedKeys).toEqual([firstKey]);
    await clock.advance(1);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR), iso(START + HOUR)]);
    const [, nextKey] = dispatch.attemptedKeys;
    expect(nextKey).toEqual(expect.any(String));
    expect(nextKey).not.toBe(firstKey);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a moved due time that is already past is tried at once using the time from the refusal", async () => {
    const { dispatch, issue, clock, timer } = rig(2);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.now === START + 2 * HOUR) issue.hours = 1;
    };

    await clock.advance(2 * HOUR);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + 2 * HOUR), iso(START + HOUR)]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("two consecutive interval changes to past due times pause the second immediate retry", async () => {
    const { dispatch, issue, clock, timer } = rig(4);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      issue.hours = 2;
    };
    dispatch.afterRecord = (answer) => {
      dispatch.afterRecord = undefined;
      expect(answer.kind).toBe("not_due");
      issue.hours = 1;
      return answer;
    };

    await clock.advance(4 * HOUR);
    const firstTimes = [iso(START + 4 * HOUR), iso(START + 2 * HOUR)];
    expect(dispatch.attemptedDueTimes).toEqual(firstTimes);
    await clock.advance(999);
    expect(dispatch.attemptedDueTimes).toEqual(firstTimes);
    await clock.advance(1);
    expect(dispatch.attemptedDueTimes).toEqual([...firstTimes, iso(START + HOUR)]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a failed relist cannot discard the due time from a not_due answer during reconnect", async () => {
    const { dispatch, issue, clock, timer } = rig(2);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      issue.hours = 1;
    };
    dispatch.holdRecords();
    await clock.advance(2 * HOUR);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + 2 * HOUR)]);

    one.timer.onConnection();
    await clock.advance(0);
    dispatch.failLists = 1;
    dispatch.releaseRecords();
    await clock.advance(0);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + 2 * HOUR), iso(START + HOUR)]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a pause notice before the record answer prevents host delivery", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.holdRecords();
    await clock.advance(HOUR);
    expect(dispatch.reminders).toHaveLength(1);

    checkIn.state = "paused";
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    dispatch.releaseRecords();
    await clock.advance(0);
    expect(one.given).toEqual([]);
  });

  test("a reminder answer that names a replacement check-in starts its schedule without a notice", async () => {
    const { dispatch, clock, timer } = rig(1);
    const original = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    let replacement: StoredCheckIn | undefined;
    dispatch.afterRecord = (answer) => {
      expect(answer.kind).toBe("recorded");
      original.state = "removed";
      replacement = dispatch.turnOn(SESSION);
      dispatch.afterRecord = undefined;
      return { kind: "replaced" };
    };

    await clock.advance(HOUR);
    expect(dispatch.reminders.map(({ checkInId }) => checkInId)).toEqual([original.id]);
    expect(one.given).toEqual([]);
    expect(dispatch.lists()).toHaveLength(3);

    if (replacement === undefined) throw new Error("the stand-in did not replace the check-in");
    await clock.advance(HOUR);
    expect(one.given).toEqual([messageOf(replacement, PROMPT)]);
  });

  test("a stale pause refusal does not discard a schedule the timer saw after resume", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      checkIn.state = "paused";
    };
    dispatch.holdRecords();
    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(dispatch.reminders).toEqual([]);

    dispatch.afterList = undefined;
    checkIn.state = "active";
    checkIn.anchor = dispatch.now;
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    dispatch.releaseRecords();
    await clock.advance(HOUR);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a notice during a record preserves a shorter interval after the delayed answer", async () => {
    const { dispatch, issue, clock, timer } = rig(2);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.holdRecords();
    await clock.advance(2 * HOUR);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([]);

    issue.hours = 1;
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    dispatch.releaseRecords();
    await clock.advance(0);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    await clock.advance(HOUR);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT), messageOf(checkIn, PROMPT)]);
  });

  test("the timer drops the old session's timers on a session switch and logs the reminder it does not give", async () => {
    const { dispatch, clock, timer, logged } = rig(1);
    let current = SESSION;
    const early = dispatch.turnOn(SESSION);
    dispatch.now += 20 * MINUTE;
    dispatch.turnOn(SESSION);
    dispatch.now += 20 * MINUTE;
    const next = dispatch.turnOn(NEXT_SESSION);
    const one = timer(() => current);
    await one.timer.start();
    dispatch.holdRecords();
    await clock.advance(20 * MINUTE);
    expect(dispatch.reminders.map((r) => r.checkInId)).toEqual([early.id]);

    current = NEXT_SESSION;
    await one.timer.start();
    expect(clock.pending.size).toBe(1);
    dispatch.releaseRecords();
    await clock.advance(HOUR);
    expect(dispatch.reminders.map((r) => r.checkInId)).toEqual([early.id, next.id]);
    expect(one.given).toEqual([messageOf(next, PROMPT)]);
    expect(logged).toEqual([
      `check-in timer: Dispatch recorded the reminder of check-in ${early.id} due at ${iso(START + HOUR)} for session ${SESSION} after this process moved to session ${NEXT_SESSION}, so that session's agent does not get it; the thread shows it, and the next due time gives a new one`,
    ]);
  });

  test("a restart for the same session gives the reminder that its old run recorded", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.holdRecords();
    await clock.advance(HOUR);
    expect(dispatch.reminders).toHaveLength(1);

    const restarted = one.timer.start();
    dispatch.releaseRecords();
    await restarted;
    await clock.advance(0);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    await clock.advance(HOUR);
    expect(dispatch.reminders).toHaveLength(2);
    expect(one.given).toHaveLength(2);
  });

  test("a session change while reading the due check-in prevents the record", async () => {
    const { dispatch, clock, timer } = rig(1);
    let current = SESSION;
    dispatch.turnOn(SESSION);
    const one = timer(() => current);
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.now >= START + HOUR) current = NEXT_SESSION;
    };

    await clock.advance(HOUR);
    expect(dispatch.records()).toEqual([]);
    expect(dispatch.reminders).toEqual([]);
    expect(one.given).toEqual([]);
  });

  test("a give that throws still leaves the next due time scheduled", async () => {
    const { dispatch, clock } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const { given, host } = clock.host();
    let throws = true;
    const timer = new CheckInTimer({
      dispatch: dispatch.client(),
      host: {
        ...host,
        give: async (text) => {
          if (throws) throw new Error("the host could not take the text");
          await host.give(text);
        },
      },
      session: () => SESSION,
    });
    await timer.start();

    await clock.advance(HOUR);
    throws = false;
    await clock.advance(HOUR);
    expect(dispatch.reminders).toHaveLength(2);
    expect(given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a reminder that the host refuses is logged as refused, not as given", async () => {
    const { dispatch, clock, informed, logged } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const { host } = clock.host();
    const timer = new CheckInTimer({
      dispatch: dispatch.client(),
      host: {
        ...host,
        give: async () => {
          throw new Error("the host could not take the text");
        },
      },
      session: () => SESSION,
      log: (line) => logged.push(line),
      info: (line) => informed.push(line),
    });
    await timer.start();
    await clock.advance(HOUR);

    expect(informed).toEqual([]);
    expect(logged).toEqual([
      `check-in timer: the host refused the reminder of check-in ${checkIn.id} due at ${iso(START + HOUR)} for session ${SESSION}: the host could not take the text`,
    ]);
  });

  test("a stopped timer asks and gives nothing", async () => {
    const { dispatch, clock, timer } = rig(1);
    dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    one.timer.stop();

    await clock.advance(3 * HOUR);
    expect(dispatch.calls).toEqual([`list ${SESSION}`]);
    expect(clock.pending.size).toBe(0);
    expect(one.given).toEqual([]);
  });

  test("after a stop, neither an answer in flight nor a notice or a connection arms a wait", async () => {
    const { dispatch, clock, timer } = rig(1);
    dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.holdRecords();
    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);

    one.timer.stop();
    dispatch.releaseRecords();
    one.timer.onNotice("check_in.changed");
    one.timer.onConnection();
    await clock.advance(3 * HOUR);
    expect(dispatch.lists()).toHaveLength(2);
    expect(dispatch.records()).toHaveLength(1);
    expect(clock.pending.size).toBe(0);
    expect(one.given).toEqual([]);
  });

  test("a reminder that Dispatch records after a stop is logged and not given", async () => {
    const { dispatch, clock, timer, logged } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.holdRecords();
    await clock.advance(HOUR);

    one.timer.stop();
    dispatch.releaseRecords();
    await clock.advance(0);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([]);
    expect(logged).toEqual([
      `check-in timer: Dispatch recorded the reminder of check-in ${checkIn.id} due at ${iso(START + HOUR)} for session ${SESSION} after the timer stopped, so that session's agent does not get it; the thread shows it, and the next due time gives a new one`,
    ]);
  });

  test("an outage of Dispatch is logged once, and once more when Dispatch answers again", async () => {
    const { dispatch, clock, timer, logged } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    dispatch.failLists = 10;
    await one.timer.start();
    await clock.advance(10 * MINUTE);
    expect(dispatch.lists()).toHaveLength(11);
    dispatch.failRecords = 5;
    await clock.advance(55 * MINUTE);

    expect(dispatch.records()).toHaveLength(6);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    const asksAgain =
      "so the timer asks again each minute and logs nothing more until Dispatch answers";
    expect(logged).toEqual([
      `check-in timer: the list of check-ins of session ${SESSION} failed, ${asksAgain}: Dispatch is unreachable`,
      "check-in timer: Dispatch answers again",
      `check-in timer: the due-time request of check-in ${checkIn.id} failed, ${asksAgain}: Dispatch is unreachable`,
      "check-in timer: Dispatch answers again",
    ]);
  });

  test("after a switch during an outage, the new session's first failure is logged", async () => {
    const { dispatch, timer, logged } = rig(1);
    let current = SESSION;
    const one = timer(() => current);
    dispatch.failLists = 2;
    await one.timer.start();
    current = NEXT_SESSION;
    await one.timer.start();

    const asksAgain =
      "so the timer asks again each minute and logs nothing more until Dispatch answers";
    expect(logged).toEqual([
      `check-in timer: the list of check-ins of session ${SESSION} failed, ${asksAgain}: Dispatch is unreachable`,
      `check-in timer: the list of check-ins of session ${NEXT_SESSION} failed, ${asksAgain}: Dispatch is unreachable`,
    ]);
  });

  test("a failed record tries again after 60 seconds and gives nothing in between", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.failRecords = 1;

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    await clock.advance(60_000 - 1);
    expect(dispatch.records()).toHaveLength(1);
    expect(one.given).toEqual([]);
    await clock.advance(1);
    expect(dispatch.records()).toHaveLength(2);
    expect(dispatch.reminders.map((r) => r.recordedAt)).toEqual([START + HOUR + 60_000]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a lost record answer is recovered once after reconnecting, with the next due time kept", async () => {
    const { dispatch, issue, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.loseRecordAnswers = 1;

    await clock.advance(HOUR);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([]);
    issue.prompt = NEW_PROMPT;
    one.timer.onConnection();
    await clock.advance(MINUTE);
    expect(dispatch.reminders).toHaveLength(1);
    expect(dispatch.attemptedDueTimes).toEqual([iso(START + HOUR), iso(START + HOUR)]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);

    await clock.advance(HOUR - MINUTE);
    expect(dispatch.reminders.map((reminder) => reminder.recordedAt)).toEqual([
      START + HOUR,
      START + 2 * HOUR,
    ]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT), messageOf(checkIn, NEW_PROMPT)]);
  });

  test("a failed list at the start tries again after 60 seconds", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    dispatch.failLists = 1;
    await one.timer.start();

    await clock.advance(60_000 - 1);
    expect(dispatch.lists()).toHaveLength(1);
    await clock.advance(1);
    expect(dispatch.lists()).toHaveLength(2);
    await clock.advance(HOUR - 60_000);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  const noRoutes = `check-in timer: Dispatch does not support check-ins, so the timer reads the check-ins of session ${SESSION} again each hour and on an Envoy connection or check_in.changed notice`;

  test("an unsupported Dispatch is checked once an hour and resumes without an event", async () => {
    const { dispatch, clock, timer, logged, informed } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    dispatch.noRoutes = true;
    const one = timer();
    await one.timer.start();

    await clock.advance(HOUR - 1);
    expect(dispatch.lists()).toHaveLength(1);
    await clock.advance(1);
    expect(dispatch.lists()).toHaveLength(2);
    await clock.advance(HOUR);
    expect(dispatch.lists()).toHaveLength(3);
    expect(dispatch.records()).toEqual([]);
    expect(logged).toEqual([]);
    expect(informed).toEqual([noRoutes]);

    dispatch.noRoutes = false;
    await clock.advance(HOUR);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
    expect(informed).toHaveLength(2);
  });

  test("an unsupported record waits for a reconnect or the next hourly check", async () => {
    const { dispatch, clock, timer, logged, informed } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.noRecordRoute = true;

    await clock.advance(2 * HOUR - 1);
    expect(dispatch.records()).toHaveLength(1);
    expect(logged).toEqual([]);
    expect(informed).toEqual([noRoutes]);
    dispatch.noRecordRoute = false;
    one.timer.onConnection();
    await clock.advance(0);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  const changes: [string, (checkIn: StoredCheckIn, issue: StoredIssue) => void][] = [
    [
      "paused",
      (checkIn) => {
        checkIn.state = "paused";
      },
    ],
    [
      "removed",
      (checkIn) => {
        checkIn.state = "removed";
      },
    ],
    [
      "on a closed issue",
      (_, issue) => {
        issue.open = false;
      },
    ],
  ];
  test.each(changes)(
    "a check-in %s with no notice stops its timer at the due time",
    async (_, change) => {
      const { dispatch, issue, clock, timer } = rig(1);
      const checkIn = dispatch.turnOn(SESSION);
      const one = timer();
      await one.timer.start();
      change(checkIn, issue);

      await clock.advance(HOUR);
      expect(dispatch.lists()).toHaveLength(2);
      expect(dispatch.records()).toEqual([]);
      expect(clock.pending.size).toBe(0);
      expect(one.given).toEqual([]);
    }
  );

  test("a refused record stops its timer and gives nothing", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.now >= START + HOUR) checkIn.state = "removed";
    };

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(clock.pending.size).toBe(0);
    await clock.advance(3 * HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(one.given).toEqual([]);
  });
});
