import { describe, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import {
  DispatchClient,
  type RecordReminderResult,
  type SessionCheckIn,
  type SessionCheckIns,
} from "@legion/envoy-client/dispatch-http";
import {
  CHECK_IN_CHANGED,
  type CheckInDispatch,
  type CheckInHost,
  CheckInTimer,
} from "./check-in-timer";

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
  readonly attemptedKeys: string[] = [];
  failLists = 0;
  failRecords = 0;
  loseRecordAnswers = 0;
  loseKeptAnswer = false;
  noRoutes = false;
  noRecordRoute = false;
  afterList: (() => void) | undefined;
  readonly #recorded = new Map<string, RecordReminderResult>();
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
        if (this.noRoutes) throw new NoRoute(`no route for GET /api/v2/agents/${asked}/check-ins`);
        if (this.failLists > 0) {
          this.failLists -= 1;
          throw new Error("Dispatch is unreachable");
        }
        const answer = this.#list(asked);
        this.afterList?.();
        return answer;
      },
      record: async (as, issueKey, id, key) => {
        await Promise.resolve();
        this.calls.push(`record ${id} as ${as}`);
        this.attemptedKeys.push(key);
        if (this.noRoutes || this.noRecordRoute) {
          throw new NoRoute(`no route for POST /api/v2/issues/${issueKey}/check-in/reminders`);
        }
        if (this.failRecords > 0) {
          this.failRecords -= 1;
          throw new Error("Dispatch is unreachable");
        }
        if (this.checkIns.get(id)?.issueKey !== issueKey) {
          return { kind: "refused", code: "CHECK_IN_NOT_FOUND" };
        }
        const replay = this.#recorded.get(key);
        if (replay !== undefined) return replay;
        const answer = this.recordAs(as, id);
        if (answer.kind === "recorded") {
          this.#recorded.set(key, this.loseKeptAnswer ? { kind: "answer_unavailable" } : answer);
          if (this.loseRecordAnswers > 0) {
            this.loseRecordAnswers -= 1;
            throw new Error("Dispatch's record answer was lost");
          }
        }
        const held = this.#held;
        if (held !== undefined) await new Promise<void>((resolve) => held.push(resolve));
        return answer;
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
        now: iso(this.now),
        state: checkIn.state,
        issue_open: issue.open,
        interval_hours: issue.hours,
        prompt: issue.prompt,
        next_due_at: active ? iso(checkIn.anchor + issue.hours * HOUR) : null,
      });
    }
    return { check_ins: checkIns };
  }

  recordAs(session: string, id: string): RecordReminderResult {
    const checkIn = this.checkIns.get(id);
    if (checkIn === undefined || checkIn.session !== session) {
      return { kind: "refused", code: "CHECK_IN_OTHER_SESSION" };
    }
    if (checkIn.state === "removed") return { kind: "refused", code: "CHECK_IN_REMOVED" };
    const issue = this.#issueOf(checkIn);
    if (!issue.open) return { kind: "refused", code: "ISSUE_CLOSED" };
    if (checkIn.state === "paused") return { kind: "refused", code: "CHECK_IN_PAUSED" };
    const dueAt = checkIn.anchor + issue.hours * HOUR;
    if (this.now < dueAt) {
      return { kind: "not_due", due_at: iso(dueAt), now: iso(this.now) };
    }
    this.reminders.push({
      checkInId: id,
      session,
      dueAt,
      recordedAt: this.now,
      text: issue.prompt,
    });
    checkIn.anchor = this.now;
    return {
      kind: "recorded",
      reminder: {
        id: `7e3a0000-0000-4000-8000-${String(this.reminders.length).padStart(12, "0")}`,
        due_at: iso(dueAt),
        recorded_at: iso(this.now),
        message: messageOf(checkIn, issue.prompt),
      },
      next_due_at: iso(this.now + issue.hours * HOUR),
      now: iso(this.now),
    };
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

function keptRefusalOfFirstKey(
  dispatch: StandInDispatch,
  firstAnswer: { readonly held?: Promise<void>; readonly lost?: boolean } = {}
) {
  const standIn = dispatch.client();
  const keys: string[] = [];
  const record: CheckInDispatch["record"] = async (session, issueKey, id, key) => {
    keys.push(key);
    if (key !== keys[0]) return standIn.record(session, issueKey, id, key);
    if (keys.length === 1) {
      await firstAnswer.held;
      if (firstAnswer.lost === true) throw new Error("Dispatch's record answer was lost");
    }
    return { kind: "refused", code: "ISSUE_NOT_FOUND" };
  };
  return { keys, dispatch: { list: standIn.list, record } };
}

function timerWith(clock: StandInClock, dispatch: CheckInDispatch) {
  const { given, host } = clock.host();
  return { given, timer: new CheckInTimer({ dispatch, host, session: () => SESSION, unrouted }) };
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

  test("of two processes at one due time, only the one whose request recorded gives the text", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const first = timer();
    const second = timer();
    await first.timer.start();
    await second.timer.start();

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(2);
    expect(dispatch.reminders).toHaveLength(1);
    expect([...first.given, ...second.given]).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a not_due answer waits for the due time that Dispatch names", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.reminders.length === 0) dispatch.recordAs(SESSION, checkIn.id);
    };

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(dispatch.lists()).toHaveLength(3);
    expect(one.given).toEqual([]);
    await clock.advance(HOUR - 1);
    expect(dispatch.records()).toHaveLength(1);
    await clock.advance(1);
    expect(dispatch.records()).toHaveLength(2);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a pause refusal relists and picks up a resumed check-in without a notice", async () => {
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.afterList = () => {
      dispatch.afterList = undefined;
      checkIn.state = "paused";
    };
    dispatch.holdRecords();

    await clock.advance(HOUR);
    expect(dispatch.records()).toHaveLength(1);
    expect(one.given).toEqual([]);
    const [refused] = dispatch.attemptedKeys;
    checkIn.state = "active";
    dispatch.releaseRecords();
    await clock.advance(0);

    expect(dispatch.attemptedKeys).toEqual([refused, expect.any(String)]);
    expect(dispatch.attemptedKeys[1]).not.toBe(refused);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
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

  test("a record goes as the session whose list named the check-in", async () => {
    const { dispatch, clock, timer, logged } = rig(1);
    let current = SESSION;
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer(() => current);
    await one.timer.start();
    dispatch.afterList = () => {
      if (dispatch.now >= START + HOUR) current = NEXT_SESSION;
    };

    await clock.advance(HOUR);
    expect(dispatch.records()).toEqual([`record ${checkIn.id} as ${SESSION}`]);
    expect(dispatch.reminders.map((r) => r.session)).toEqual([SESSION]);
    expect(one.given).toEqual([]);
    expect(logged).toEqual([
      `check-in timer: Dispatch recorded the reminder of check-in ${checkIn.id} due at ${iso(START + HOUR)} for session ${SESSION} after this process moved to session ${NEXT_SESSION}, so that session's agent does not get it; the thread shows it, and the next due time gives a new one`,
    ]);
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
    const { dispatch, clock, timer } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.loseRecordAnswers = 1;

    await clock.advance(HOUR);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([]);
    one.timer.onConnection();
    await clock.advance(MINUTE);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);

    await clock.advance(HOUR - MINUTE);
    expect(dispatch.reminders.map((reminder) => reminder.recordedAt)).toEqual([
      START + HOUR,
      START + 2 * HOUR,
    ]);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT), messageOf(checkIn, PROMPT)]);
  });

  test("a write with no kept answer skips its reminder and waits for the next due time", async () => {
    const { dispatch, clock, timer } = rig(1);
    dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.loseKeptAnswer = true;
    dispatch.loseRecordAnswers = 1;

    await clock.advance(HOUR + MINUTE);
    const [first] = dispatch.attemptedKeys;
    expect(first).toEqual(expect.any(String));
    expect(dispatch.attemptedKeys).toEqual([first, first]);
    expect(dispatch.reminders).toHaveLength(1);
    expect(one.given).toEqual([]);

    dispatch.loseKeptAnswer = false;
    await clock.advance(HOUR - MINUTE - 1);
    expect(dispatch.attemptedKeys).toEqual([first, first]);
    await clock.advance(1);
    expect(dispatch.attemptedKeys).toEqual([first, first, expect.any(String)]);
    expect(dispatch.attemptedKeys[2]).not.toBe(first);
    expect(dispatch.reminders.map(({ recordedAt }) => recordedAt)).toEqual([
      START + HOUR,
      START + 2 * HOUR,
    ]);
    expect(one.given).toHaveLength(1);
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

  const noRoutes = `check-in timer: Dispatch has no check-in routes, so the timer reads the check-ins of session ${SESSION} again only at the next Envoy connection or check_in.changed notice`;

  test("against a Dispatch without the check-in routes, the timer logs once at info and lists again only on a connection or a notice", async () => {
    const { dispatch, clock, timer, logged, informed } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    dispatch.noRoutes = true;
    const one = timer();
    await one.timer.start();

    await clock.advance(3 * HOUR);
    expect(dispatch.lists()).toHaveLength(1);
    one.timer.onConnection();
    await clock.advance(HOUR);
    expect(dispatch.lists()).toHaveLength(2);
    expect(logged).toEqual([]);
    expect(informed).toEqual([noRoutes]);
    dispatch.noRoutes = false;
    one.timer.onNotice("check_in.changed");
    await clock.advance(0);
    expect(one.given).toEqual([messageOf(checkIn, PROMPT)]);
  });

  test("a record that Dispatch has no route for drops its wait until a connection or a notice", async () => {
    const { dispatch, clock, timer, logged, informed } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const one = timer();
    await one.timer.start();
    dispatch.noRecordRoute = true;

    await clock.advance(3 * HOUR);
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

  test("a refusal that Dispatch keeps under the record's key goes out once, not each minute, until a notice", async () => {
    const { dispatch, clock, logged } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const posted: string[] = [];
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      (async (input: string | URL | Request, init?: RequestInit) => {
        const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER) ?? "";
        posted.push(`${init?.method} ${new URL(String(input)).pathname} ${key}`);
        return Response.json(
          { code: "INVALID_INPUT", error: "a refusal this timer has no case for" },
          { status: 400, headers: { [IDEMPOTENCY_KEY_HEADER]: key } }
        );
      }) as typeof fetch,
      { sleep: async () => undefined }
    );
    const { host } = clock.host();
    const timer = new CheckInTimer({
      dispatch: {
        list: dispatch.client().list,
        record: (session, issueKey, id, key) =>
          client.recordCheckInReminder(session, issueKey, id, key),
      },
      host,
      session: () => SESSION,
      log: (line) => logged.push(line),
      unrouted,
    });
    await timer.start();

    await clock.advance(HOUR + 10 * MINUTE);
    expect(posted).toHaveLength(1);
    expect(posted[0]).toStartWith(`POST /api/v2/issues/${ISSUE}/check-in/reminders `);
    expect(logged).toEqual([
      `check-in timer: Dispatch refused the reminder of check-in ${checkIn.id}: INVALID_INPUT`,
    ]);

    timer.onNotice(CHECK_IN_CHANGED);
    await clock.advance(0);
    expect(posted).toHaveLength(2);
    expect(posted[1]).not.toBe(posted[0]);
  });

  test("a refusal that does not echo the record's key is sent again with that key, and a good credential then gives one reminder", async () => {
    const { dispatch, clock, logged } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const keys: string[] = [];
    let readOnly = true;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      (async (_: string | URL | Request, init?: RequestInit) => {
        const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER) ?? "";
        keys.push(key);
        if (readOnly) {
          return Response.json(
            { code: "READ_ONLY_TOKEN", error: "this token may only read" },
            { status: 403 }
          );
        }
        const { check_in_id: id } = JSON.parse(String(init?.body)) as { check_in_id: string };
        const { kind, ...recorded } = dispatch.recordAs(SESSION, id);
        expect(kind).toBe("recorded");
        return Response.json(recorded, { status: 201, headers: { [IDEMPOTENCY_KEY_HEADER]: key } });
      }) as typeof fetch,
      { sleep: async () => undefined }
    );
    const { given, host } = clock.host();
    const timer = new CheckInTimer({
      dispatch: {
        list: dispatch.client().list,
        record: (session, issueKey, id, key) =>
          client.recordCheckInReminder(session, issueKey, id, key),
      },
      host,
      session: () => SESSION,
      log: (line) => logged.push(line),
      unrouted,
    });
    await timer.start();

    await clock.advance(HOUR);
    expect(keys).toHaveLength(1);
    expect(given).toEqual([]);

    readOnly = false;
    await clock.advance(MINUTE);
    expect(keys).toEqual([keys[0], keys[0]]);
    expect(given).toHaveLength(1);
    expect(given[0]).toContain(checkIn.issueKey);

    await clock.advance(10 * MINUTE);
    expect(keys).toHaveLength(2);
    expect(given).toHaveLength(1);
  });

  test("a kept refusal that answers after notices of an interval changed and changed back reads the list again and gives one reminder", async () => {
    const { dispatch, issue, clock } = rig(1);
    dispatch.turnOn(SESSION);
    const held = Promise.withResolvers<void>();
    const refusing = keptRefusalOfFirstKey(dispatch, { held: held.promise });
    const { given, timer } = timerWith(clock, refusing.dispatch);
    await timer.start();
    await clock.advance(HOUR);
    expect(refusing.keys).toHaveLength(1);

    issue.hours = 2;
    timer.onNotice(CHECK_IN_CHANGED);
    await clock.advance(0);
    issue.hours = 1;
    timer.onNotice(CHECK_IN_CHANGED);
    await clock.advance(0);
    held.resolve();
    await clock.advance(MINUTE);

    expect(refusing.keys).toHaveLength(2);
    expect(refusing.keys[1]).not.toBe(refusing.keys[0]);
    expect(given).toHaveLength(1);
  });

  test("a kept refusal that answers after a takeover and a takeover back at the same due time reads the list again and gives one reminder", async () => {
    const { dispatch, clock } = rig(1);
    const checkIn = dispatch.turnOn(SESSION);
    const held = Promise.withResolvers<void>();
    const refusing = keptRefusalOfFirstKey(dispatch, { held: held.promise });
    const { given, timer } = timerWith(clock, refusing.dispatch);
    await timer.start();
    await clock.advance(HOUR);

    checkIn.session = NEXT_SESSION;
    timer.onNotice(CHECK_IN_CHANGED);
    checkIn.session = SESSION;
    timer.onNotice(CHECK_IN_CHANGED);
    await clock.advance(0);
    held.resolve();
    await clock.advance(MINUTE);

    expect(refusing.keys).toHaveLength(2);
    expect(refusing.keys[1]).not.toBe(refusing.keys[0]);
    expect(given).toHaveLength(1);
  });

  test("a kept refusal that answers after a new connection reads the list again and gives one reminder", async () => {
    const { dispatch, clock } = rig(1);
    dispatch.turnOn(SESSION);
    const held = Promise.withResolvers<void>();
    const refusing = keptRefusalOfFirstKey(dispatch, { held: held.promise });
    const { given, timer } = timerWith(clock, refusing.dispatch);
    await timer.start();
    await clock.advance(HOUR);

    timer.onConnection();
    await clock.advance(0);
    held.resolve();
    await clock.advance(MINUTE);

    expect(refusing.keys).toHaveLength(2);
    expect(refusing.keys[1]).not.toBe(refusing.keys[0]);
    expect(given).toHaveLength(1);
  });

  test("a kept refusal whose answer was lost, replayed under its key after a notice moved the due time, gives the reminder of the new due time", async () => {
    const { dispatch, issue, clock } = rig(1);
    dispatch.turnOn(SESSION);
    const refusing = keptRefusalOfFirstKey(dispatch, { lost: true });
    const { given, timer } = timerWith(clock, refusing.dispatch);
    await timer.start();
    await clock.advance(HOUR);
    expect(refusing.keys).toHaveLength(1);

    issue.hours = 2;
    timer.onNotice(CHECK_IN_CHANGED);
    await clock.advance(MINUTE);
    const [key] = refusing.keys;
    expect(refusing.keys).toEqual([key, key]);
    expect(given).toEqual([]);

    await clock.advance(HOUR);
    expect(refusing.keys).toHaveLength(3);
    expect(refusing.keys[2]).not.toBe(key);
    expect(given).toHaveLength(1);
  });

  test("a kept refusal whose answer was lost, replayed under its key after the due time moved without a notice, gives the reminder of the new due time", async () => {
    const { dispatch, issue, clock } = rig(1);
    dispatch.turnOn(SESSION);
    const refusing = keptRefusalOfFirstKey(dispatch, { lost: true });
    const { given, timer } = timerWith(clock, refusing.dispatch);
    await timer.start();
    await clock.advance(HOUR);

    issue.hours = 2;
    await clock.advance(MINUTE);
    const [key] = refusing.keys;
    expect(refusing.keys).toEqual([key, key]);

    await clock.advance(HOUR);
    expect(refusing.keys).toHaveLength(3);
    expect(refusing.keys[2]).not.toBe(key);
    expect(given).toHaveLength(1);
  });
});
