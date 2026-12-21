import { describe, expect, test } from "bun:test";
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts";
import { NoRelaySubjectError } from "@legion/envoy-client/relay-registration";
import { createEnvoyClient, EnvoyApiError } from "@legion/envoy-client/transport";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  heartbeatStopAfterMs,
  RegistrationWatchdog,
  registrationWatchdogWindowMs,
} from "./registration-watchdog";
import {
  formatWatchdogTransition,
  type WatchdogEvent,
  type WatchdogTransition,
  watchdogFailureReason,
} from "./registration-watchdog-log";
import { createQueue } from "./task-queue";

describe("registration watchdog timing settings", () => {
  test.each([
    undefined,
    "",
    " ",
    "invalid",
    "NaN",
    "Infinity",
    "-Infinity",
    "1e999",
    "0",
    "-0",
    "-1",
  ])("%p preserves the production window and disables the heartbeat stop", (raw) => {
    expect(registrationWatchdogWindowMs(raw)).toBe(SESSION_LIVE_WINDOW_MS);
    expect(heartbeatStopAfterMs(raw)).toBeUndefined();
  });

  test.each([
    ["0.1", 25],
    ["24", 25],
    ["25", 25],
    ["25.5", 25.5],
    ["60000", 60_000],
    [" 125 ", 125],
    ["2147483647", 2_147_483_647],
    ["2147483648", 2_147_483_647],
    ["1e308", 2_147_483_647],
  ] as const)("%s resolves both timing settings to %d ms", (raw, expected) => {
    expect(registrationWatchdogWindowMs(raw)).toBe(expected);
    expect(heartbeatStopAfterMs(raw)).toBe(expected);
  });
});

/**
 * A watchdog over a clock and a heartbeat the row drives by hand. `state` is what the extension
 * would answer: when the heartbeat running now was armed and when its own interval last ticked,
 * and when the session's last registration was accepted. A takeover arms a heartbeat of the
 * extension's own, as the extension does, which has not ticked yet. Each takeover and retry goes to
 * `actions` with the time it ran at, each transition to `events`, and each failed reading to
 * `failures`.
 */
function watchdog(windowMs: number = SESSION_LIVE_WINDOW_MS) {
  const state = {
    now: 0,
    armedAt: undefined as number | undefined,
    tickedAt: undefined as number | undefined,
    registeredAt: undefined as number | undefined,
    /** What a reading of the registration throws, while set. */
    throwing: undefined as Error | undefined,
  };
  const actions: string[] = [];
  const events: WatchdogEvent[] = [];
  const failures: unknown[] = [];
  const dog = new RegistrationWatchdog({
    now: () => state.now,
    windowMs,
    registeredAt: () => {
      if (state.throwing !== undefined) throw state.throwing;
      return state.registeredAt;
    },
    armedAt: () => state.armedAt,
    tickedAt: () => state.tickedAt,
    takeOver: () => {
      actions.push(`takeover@${state.now}`);
      state.armedAt = state.now;
      state.tickedAt = undefined;
    },
    retry: () => {
      actions.push(`retry@${state.now}`);
    },
    transition: (event) => events.push(event),
    failed: (error) => failures.push(error),
  });
  // When the extension's timer runs the next reading: each reading answers the delay to the one
  // after it, and a timer that fires late fires `jitter` later than that.
  let next = 0;
  let late = 0;
  return {
    state,
    actions,
    events,
    failures,
    dog,
    /** One reading at `at`, off the timer's schedule, and the delay it answers. */
    read: (at: number): number => {
      state.now = at;
      return dog.check();
    },
    /** Every reading the timer runs up to `until`, each fired that reading's `jitter` late. */
    run: (until: number, jitter: readonly number[] = [0]): void => {
      while (next <= until) {
        state.now = next;
        next = state.now + dog.check() + (jitter[late % jitter.length] ?? 0);
        late += 1;
      }
    },
    /** The action of each transition, in order. */
    said: (): string[] => events.map((event) => event.action),
  };
}

/** The gaps between the times of `actions` (`takeover@<t>`, `retry@<t>`). */
function gaps(actions: readonly string[]): number[] {
  const times = actions.map((action) => Number(action.slice(action.indexOf("@") + 1)));
  return times.slice(1).map((at, index) => at - (times[index] ?? 0));
}

describe("the watchdog over a heartbeat that stopped", () => {
  test("a watchdog whose session armed no heartbeat reads every 30 s, takes nothing over and says nothing at its stop", () => {
    const { dog, actions, events, read, run } = watchdog();
    run(60 * 60_000);
    expect(read(60 * 60_000 + 1)).toBe(30_000);
    dog.stop();
    dog.stopped();
    expect(actions).toEqual([]);
    expect(events).toEqual([]);
  });

  test("a window of 1 s is read a tenth of it apart", () => {
    const { state, read } = watchdog(1_000);
    state.armedAt = 0;
    state.registeredAt = 0;
    expect(read(10)).toBe(100);
  });

  test("a session whose registrations are accepted is left alone, its heartbeat ticking or not", () => {
    const { state, actions, events, run } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    for (let at = 60_000; at <= 30 * 60_000; at += 60_000) {
      run(at);
      state.registeredAt = at;
    }
    expect(actions).toEqual([]);
    expect(events).toEqual([]);
  });

  test("a heartbeat that still ticks is left alone, however long the listener refuses", () => {
    const { state, actions, events, run } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    for (let at = 90_000; at <= 30 * 60_000; at += 90_000) {
      run(at);
      state.tickedAt = at;
    }
    expect(actions).toEqual([]);
    expect(events).toEqual([]);
  });

  test("a heartbeat with no tick and no accepted registration for a whole window is taken over then, and not before", () => {
    const { state, actions, events, read } = watchdog();
    state.armedAt = 0;
    state.tickedAt = 10_000;
    state.registeredAt = 20_000;

    read(319_999);
    expect(actions).toEqual([]);

    expect(read(320_000)).toBe(30_000);
    expect(actions).toEqual(["takeover@320000"]);
    expect(events).toEqual([
      {
        action: "restarted",
        sinceTickMs: 310_000,
        sinceRegistrationMs: 300_000,
        windowMs: 300_000,
      },
    ]);
  });

  test("a heartbeat armed whose interval never ticked is taken over a whole window after it was armed", () => {
    const { state, actions, events, read } = watchdog();
    state.armedAt = 50_000;

    read(349_999);
    expect(actions).toEqual([]);

    read(350_000);
    expect(actions).toEqual(["takeover@350000"]);
    expect(events).toEqual([
      {
        action: "restarted",
        sinceTickMs: 300_000,
        sinceRegistrationMs: undefined,
        windowMs: 300_000,
      },
    ]);
  });

  test("a takeover whose registration fails says so once in its episode, and a failure outside one says nothing", () => {
    const { state, dog, events, read } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    dog.registrationFailed("other");
    expect(events).toEqual([]);

    read(300_000);
    dog.registrationFailed("status-503");
    dog.registrationFailed("unreachable");
    read(330_000);
    dog.registrationFailed("unreachable");

    expect(events.slice(1)).toEqual([
      { action: "registration-failed", restarts: 1, reason: "status-503" },
    ]);
  });

  test("a takeover whose registration fails in a later episode says so again", () => {
    const { state, dog, events, read } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    read(300_000);
    dog.registrationFailed("status-503");
    state.registeredAt = 312_000;
    read(330_000);

    read(612_000);
    dog.registrationFailed("unreachable");

    expect(events.map((event) => event.action)).toEqual([
      "restarted",
      "registration-failed",
      "recovered",
      "restarted",
      "registration-failed",
    ]);
    expect(events[4]).toEqual({
      action: "registration-failed",
      restarts: 1,
      reason: "unreachable",
    });
  });

  test("with nothing recovering, its tries come one reading interval and then 60 s apart, never further, and it says restarted once", () => {
    const { state, actions, said, run } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;

    run(300_000 + 20 * 60_000);

    expect(actions.slice(0, 6)).toEqual([
      "takeover@300000",
      "retry@330000",
      "retry@390000",
      "retry@450000",
      "retry@510000",
      "retry@570000",
    ]);
    const between = gaps(actions);
    expect(between.length).toBeGreaterThan(15);
    expect(Math.max(...between)).toBe(60_000);
    expect(Math.min(...between)).toBeGreaterThanOrEqual(30_000);
    // A retry ticks the heartbeat the takeover armed: only one that has gone a whole window
    // without a tick is replaced.
    expect(
      gaps(actions.filter((action) => action.startsWith("takeover@"))).every(
        (gap) => gap >= 300_000
      )
    ).toBe(true);
    expect(said().filter((action) => action === "restarted")).toHaveLength(1);
  });

  test("its tries double from one reading interval, so a short window shows every step of the ladder", () => {
    const { state, actions, run } = watchdog(1_000);
    state.armedAt = 0;
    state.registeredAt = 0;

    run(2_500);

    // A window of 1 s is read every 100 ms: the tries come 100, 200 and 400 ms apart, and the try
    // due 800 ms later replaces the heartbeat the takeover armed, which has gone a window untouched.
    expect(actions).toEqual([
      "takeover@1000",
      "retry@1100",
      "retry@1300",
      "retry@1700",
      "takeover@2500",
    ]);
    expect(gaps(actions)).toEqual([100, 200, 400, 800]);
  });

  test("a reading that fires late tries at once, and one that fires close to a retry's due time wakes at that time", () => {
    const { state, actions, read } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;

    expect(read(300_000)).toBe(30_000);
    expect(read(330_007)).toBe(30_000);
    expect(actions).toEqual(["takeover@300000", "retry@330007"]);
    // The next retry is due at 390 007. The reading scheduled for 360 007 fires at 389 990.
    expect(read(389_990)).toBe(17);
    expect(read(390_007)).toBe(30_000);
    expect(actions).toEqual(["takeover@300000", "retry@330007", "retry@390007"]);
  });

  test("readings that each fire late still try at each retry's due time, never a reading later", () => {
    const jitter = [0, 7, 3, 12, 0, 29, 1, 18];
    const { state, actions, run } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;

    run(300_000 + 20 * 60_000, jitter);

    const between = gaps(actions);
    expect(between.length).toBeGreaterThan(15);
    expect(between[0]).toBeGreaterThanOrEqual(30_000);
    expect(between[0]).toBeLessThanOrEqual(30_000 + 29);
    for (const gap of between.slice(1)) {
      expect(gap).toBeGreaterThanOrEqual(30_000);
      expect(gap).toBeLessThanOrEqual(60_000 + 29);
    }
  });

  test("an accepted registration ends the episode at the next reading, with its takeovers and its length, and starts the delays again", () => {
    const { state, actions, events, read } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    read(300_000);
    state.registeredAt = 312_000;

    read(330_000);
    expect(events.slice(1)).toEqual([{ action: "recovered", restarts: 1, episodeMs: 12_000 }]);
    expect(actions).toEqual(["takeover@300000"]);

    for (let at = 360_000; at <= 600_000; at += 30_000) read(at);
    expect(actions).toEqual(["takeover@300000"]);
    read(612_000);
    read(642_000);
    expect(actions).toEqual(["takeover@300000", "takeover@612000", "retry@642000"]);
    expect(events.map((event) => event.action)).toEqual(["restarted", "recovered", "restarted"]);
  });

  test("a tick of the heartbeat it armed rests its tries, and a takeover after that heartbeat stops too stays in the episode", () => {
    const { state, actions, events, run } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    run(330_000);
    expect(actions).toEqual(["takeover@300000", "retry@330000"]);

    for (let at = 345_000; at <= 885_000; at += 90_000) {
      run(at);
      state.tickedAt = at;
    }
    run(1_184_999);
    expect(actions).toEqual(["takeover@300000", "retry@330000"]);

    run(1_215_000);
    expect(actions).toHaveLength(3);
    expect(actions[2]?.startsWith("takeover@")).toBe(true);
    state.registeredAt = state.now;
    run(1_260_000);

    expect(actions).toHaveLength(3);
    expect(events.map((event) => event.action)).toEqual(["restarted", "recovered"]);
    expect(events[1]).toMatchObject({ action: "recovered", restarts: 2 });
  });

  test("an interval tick in the same millisecond as a retry rests the retry ladder", () => {
    const { state, actions, read } = watchdog(1_000);
    state.armedAt = 0;
    state.registeredAt = 0;
    read(1_000);
    read(1_100);
    state.tickedAt = 1_100;
    read(1_200);
    read(1_300);

    expect(actions).toEqual(["takeover@1000", "retry@1100"]);
  });

  test("a reading that throws is reported, takes nothing over, and the readings after it go on", () => {
    const { state, actions, failures, read } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    const thrown = new Error("the registration state could not be read");
    state.throwing = thrown;

    expect(read(300_000)).toBe(30_000);
    expect(failures).toEqual([thrown]);
    expect(actions).toEqual([]);

    state.throwing = undefined;
    read(330_000);
    expect(actions).toEqual(["takeover@330000"]);
    expect(failures).toEqual([thrown]);
  });

  test("a watchdog stopped with no episode open takes nothing over and says stopped once", () => {
    const { state, dog, actions, events, run } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    run(100_000);

    dog.stop();
    run(100_000 + 4 * 300_000);
    dog.stopped();
    dog.stopped();

    expect(actions).toEqual([]);
    expect(events).toEqual([{ action: "stopped", restarts: 0, episodeMs: 0 }]);
  });

  test("a watchdog stopped in an episode says how long the episode ran until the stop, and nothing after", () => {
    const { state, dog, actions, events, read } = watchdog();
    state.armedAt = 0;
    state.registeredAt = 0;
    read(300_000);
    dog.registrationFailed("unreachable");

    state.now = 312_000;
    dog.stop();
    state.now = 312_900;
    dog.stopped();
    dog.registrationFailed("unreachable");
    for (let at = 330_000; at <= 312_000 + 4 * 300_000; at += 30_000) read(at);

    expect(actions).toEqual(["takeover@300000"]);
    expect(events).toEqual([
      {
        action: "restarted",
        sinceTickMs: 300_000,
        sinceRegistrationMs: 300_000,
        windowMs: 300_000,
      },
      { action: "registration-failed", restarts: 1, reason: "unreachable" },
      { action: "stopped", restarts: 1, episodeMs: 12_000 },
    ]);
  });
});

describe("the watchdog's transition lines", () => {
  const identity = { session: "ses_watch", pid: 4242, generation: "7" };

  test.each([
    [
      "restarted",
      {
        ...identity,
        action: "restarted",
        sinceTickMs: 310_000,
        sinceRegistrationMs: 300_000,
        windowMs: 300_000,
      },
      "envoy-watchdog: restarted session=ses_watch pid=4242 generation=7 since_tick_ms=310000 since_registration_ms=300000 window_ms=300000",
    ],
    [
      "restarted with no registration ever accepted",
      {
        ...identity,
        action: "restarted",
        sinceTickMs: 300_000,
        sinceRegistrationMs: undefined,
        windowMs: 300_000,
      },
      "envoy-watchdog: restarted session=ses_watch pid=4242 generation=7 since_tick_ms=300000 since_registration_ms=none window_ms=300000",
    ],
    [
      "registration-failed",
      { ...identity, action: "registration-failed", restarts: 1, reason: "status-503" },
      "envoy-watchdog: registration-failed session=ses_watch pid=4242 generation=7 restarts=1 reason=status-503",
    ],
    [
      "recovered",
      { ...identity, action: "recovered", restarts: 2, episodeMs: 910_000 },
      "envoy-watchdog: recovered session=ses_watch pid=4242 generation=7 restarts=2 episode_ms=910000",
    ],
    [
      "stopped",
      { ...identity, action: "stopped", restarts: 0, episodeMs: 0 },
      "envoy-watchdog: stopped session=ses_watch pid=4242 generation=7 restarts=0 episode_ms=0",
    ],
  ] satisfies [string, WatchdogTransition, string][])(
    "a %s transition is one line of its fixed fields",
    (_name, transition, line) => {
      expect(formatWatchdogTransition(transition)).toBe(line);
    }
  );

  test.each([
    [undefined, "-"],
    ["", "-"],
    ["12", "12"],
    ["007", "007"],
    ["-3", "-"],
    ["1.5", "-"],
    ["7 rm", "-"],
    ["12\n", "-"],
    ["\u0663", "-"],
  ] as const)("LEGION_GENERATION %p is written as generation=%s", (generation, written) => {
    expect(
      formatWatchdogTransition({
        session: "ses_watch",
        pid: 4242,
        generation,
        action: "stopped",
        restarts: 0,
        episodeMs: 0,
      })
    ).toBe(
      `envoy-watchdog: stopped session=ses_watch pid=4242 generation=${written} restarts=0 episode_ms=0`
    );
  });

  test("a transition handed more than its own fields writes its own fields alone", () => {
    const token = fixtureSecret("listener");
    const carried = {
      ...identity,
      action: "registration-failed",
      restarts: 1,
      reason: "status-401",
      error: `the listener refused Bearer ${token}`,
      url: `http://watch:${token}@envoy.test/v1/interests/subscribe`,
      authorization: `Bearer ${token}`,
    } as WatchdogTransition;

    expect(formatWatchdogTransition(carried)).toBe(
      "envoy-watchdog: registration-failed session=ses_watch pid=4242 generation=7 restarts=1 reason=status-401"
    );
  });
});

describe("the reason a registration the watchdog drove failed", () => {
  const token = fixtureSecret("listener");

  /** What a listener call made through the real client rejects with, for a fetch of `answer`. */
  async function rejection(answer: () => Promise<Response>): Promise<unknown> {
    const client = createEnvoyClient({ baseUrl: "http://envoy.test", fetch: answer, retry: false });
    return client.getInterest("ses_watch").then(
      () => undefined,
      (error: unknown) => error
    );
  }

  test("a pass abandoned at its deadline is abandoned", async () => {
    const queue = createQueue(
      () => 1,
      () => ({ handle: undefined, refusal: undefined })
    );
    const abandoned = await queue
      .run(() => new Promise<never>(() => undefined))
      .then(
        () => undefined,
        (error: unknown) => error
      );

    expect(watchdogFailureReason(abandoned)).toBe("abandoned");
  });

  test("a registration refused for want of a relay subject is inbound", () => {
    expect(
      watchdogFailureReason(new NoRelaySubjectError("this session holds no relay subject"))
    ).toBe("inbound");
  });

  test.each([400, 401, 404, 503])("a listener's answer of %d is its status", async (status) => {
    const refused = await rejection(async () =>
      Response.json({ error: `refused Bearer ${token}` }, { status })
    );

    expect(refused).toBeInstanceOf(EnvoyApiError);
    expect(watchdogFailureReason(refused)).toBe(`status-${status}`);
  });

  test("a listener call that got no answer is unreachable", async () => {
    const unanswered = await rejection(async () => {
      throw new TypeError(`connect ECONNREFUSED http://watch:${token}@envoy.test`);
    });

    expect(watchdogFailureReason(unanswered)).toBe("unreachable");
  });

  test.each([
    ["an error of the pass's own", new Error(`the role move failed for Bearer ${token}`)],
    ["a thrown string", `Bearer ${token}`],
    ["nothing", undefined],
  ])("%s is other", (_what, thrown) => {
    expect(watchdogFailureReason(thrown)).toBe("other");
  });
});
