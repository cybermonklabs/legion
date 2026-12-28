import { describe, expect, setSystemTime, test } from "bun:test";
import { BUS_UNANSWERED_PREFIX } from "@legion/contracts";
import { INBOUND_FIRST_OPEN_BOUND_MS } from "@legion/envoy-client/inbound-outage";
import { settled, until } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import {
  bootConsumer,
  peer,
  RELAY,
  type Registration,
  SESSION,
} from "../test/consumer-delivery-session";
import {
  onPassClock,
  rowLogSink,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
  useListenerRetryDelay,
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";

useExtensionHarness();
useListenerRetryDelay(0);

const RECEIVED_NOTHING = /receive[sd]? nothing/;

describe("consumer delivery", () => {
  for (const refusal of [
    { status: 503, reason: "no_grant" },
    { status: 409, reason: "not_requested" },
    { status: 413, reason: "too_large" },
  ] as const) {
    test(
      `a registration refused ${refusal.status} ${refusal.reason} leaves the session running without a notice, the next heartbeat asks again, and the accepted registration produces no restored card`,
      inRow(async () => {
        await onPassClock(async (clock) => {
          const session = await bootConsumer(`consumer-refused-${refusal.reason}`, {
            refuse: refusal,
            clock,
          });

          // R3: non-github_withheld outages produce no cards or pane notices.
          expect(session.cards("Envoy inbound unavailable")).toEqual([]);
          expect(session.fixture.tools.map((tool) => tool.name)).toContain("envoy_send");
          expect(session.subscriptions()).toEqual([`agentstream.${SESSION}.control`, RELAY]);

          session.accept();
          await session.tick(clock);
          // R3: no restored card for non-github_withheld outages.
          expect(session.cards("Envoy inbound restored")).toEqual([]);
          const inbox = session.relay(3, peer(`after-${refusal.reason}`));
          const answered = () => session.replies(inbox).includes("done");
          await clock.hold(
            "the done answer to the frame relayed after the accepted registration",
            answered
          );

          expect(session.cards(`evt-after-${refusal.reason}`)).toHaveLength(1);
          await session.tick(clock);
          expect(session.cards("Envoy inbound restored")).toEqual([]);
        });
      })
    );
  }

  // If this test fails because it is brittle, delete it.
  test(
    "a session whose NATS connection opens a few seconds after its start shows no inbound-unavailable notice and receives a message sent to it",
    inRow(async () => {
      natsState.failConnects = 99;
      const session = await bootConsumer("consumer-start-race", { withoutRelay: true });
      const start = Date.now();
      try {
        setSystemTime(new Date(start + 15_000));
        await session.tickWithoutNats();
        natsState.failConnects = 0;
        setSystemTime(new Date(start + 30_000));
        await session.tick();
        const inbox = session.relay(1, peer("start-race"));
        await until(
          "the frame's done",
          rowProbe(() => session.replies(inbox).includes("done"))
        );

        expect(session.cards("evt-start-race")).toHaveLength(1);
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        expect(
          session.notifications.filter((message) =>
            message.includes("inbound messages are unavailable")
          )
        ).toEqual([]);
        expect(session.cards("Envoy inbound restored")).toEqual([]);
      } finally {
        setSystemTime();
        await session.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a session whose relay open still fails past the bound is logged but not told, and the message stored meanwhile arrives once back",
    inRow(async () => {
      natsState.failConnects = 99;
      const session = await bootConsumer("consumer-start-outage", { withoutRelay: true });
      const start = Date.now();
      const pastBound = start + INBOUND_FIRST_OPEN_BOUND_MS + 1_000;
      try {
        setSystemTime(new Date(pastBound));
        await session.tickWithoutNats();
        // R3: no cards or pane notifications for non-github_withheld outages.
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        setSystemTime(new Date(pastBound + 15_000));
        await session.tickWithoutNats();
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        expect(
          session.notifications.filter((message) =>
            message.includes("inbound messages are unavailable")
          )
        ).toEqual([]);

        natsState.failConnects = 0;
        setSystemTime(new Date(pastBound + 30_000));
        await session.tick();
        // R3: no restored card for non-github_withheld outages.
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        expect(
          session.notifications.filter((message) => message.includes("inbound messages are back"))
        ).toEqual([]);
        const inbox = session.relay(4, peer("stored-meanwhile"), {
          storedAt: new Date(pastBound + 5_000),
        });
        await until(
          "the frame's done",
          rowProbe(() => session.replies(inbox).includes("done"))
        );
        expect(session.cards("evt-stored-meanwhile")).toHaveLength(1);

        await session.tick();
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
      } finally {
        setSystemTime();
        await session.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "the first registration that finds no relay subject is logged at once at warn, and no notice, card or pane note is sent even past the bound",
    inRow(async () => {
      const logged: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(`${entry.level} ${entry.message}`);
      });
      natsState.failConnects = 99;
      const session = await bootConsumer("consumer-start-race-logged", { withoutRelay: true });
      const start = Date.now();
      const found = () =>
        logged.filter((line) =>
          line.startsWith(
            "warn envoy: a registration found that this session holds no relay subject"
          )
        );
      const told = () => ({
        cards: session.cards("Envoy inbound unavailable").length,
        notes: session.notifications.filter((message) =>
          message.includes("inbound messages are unavailable")
        ).length,
      });
      try {
        await until(
          "the log line",
          rowProbe(() => found().length > 0)
        );
        expect(found()).toEqual([
          "warn envoy: a registration found that this session holds no relay subject, because its relay subject could not be opened: CONNECTION_REFUSED",
        ]);
        expect(logged.filter((line) => RECEIVED_NOTHING.test(line))).toEqual([]);
        expect(told()).toEqual({ cards: 0, notes: 0 });

        setSystemTime(new Date(start + 15_000));
        await session.tickWithoutNats();
        expect(found()).toHaveLength(1);
        expect(told()).toEqual({ cards: 0, notes: 0 });

        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 1_000));
        await session.tickWithoutNats();
        // R3: no cards or pane notices for non-github_withheld outages.
        expect(told()).toEqual({ cards: 0, notes: 0 });
        expect(
          logged.filter((line) => line.startsWith("warn envoy: this session receives nothing: "))
        ).toHaveLength(1);
        expect(
          logged.filter((line) => line.startsWith("warn envoy: a registration found that "))
        ).toHaveLength(1);
      } finally {
        setSystemTime();
        await session.stop();
        stopSink();
      }
    })
  );

  test(
    "a registration the listener refuses is logged but produces no card or pane notice",
    inRow(async () => {
      const session = await bootConsumer("consumer-refused-at-once", {
        refuse: { status: 503, reason: "no_grant" },
      });

      expect(session.registrations[0]?.relaySubscribed).toBe(true);
      // R3: no cards or pane notices for non-github_withheld outages.
      expect(session.cards("Envoy inbound unavailable")).toEqual([]);
      expect(
        session.notifications.filter((message) =>
          message.includes("inbound messages are unavailable (")
        )
      ).toEqual([]);
    })
  );

  test(
    "a listener that refuses the session again and again logs each outage and restore, but writes no card and no pane notice",
    inRow(async () => {
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: this session receives ")) logged.push(entry.message);
      });
      const refusal = { status: 503, reason: "consumer_error" } as const;
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-refused-flapping", { refuse: refusal, clock });
        const flapOnce = async () => {
          const before = logged.length;
          session.refuse(refusal);
          await session.tick(clock);
          await clock.steppingUntil(
            "the refusal logged",
            () => logged.length > before,
            60_000,
            100
          );
          session.accept();
          await session.tick(clock);
        };
        session.accept();
        await session.tick(clock);
        await flapOnce();
        await flapOnce();
        // R3: no cards or pane notices for non-github_withheld outages.
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        expect(
          session.notifications.filter((message) =>
            message.includes("inbound messages are unavailable")
          )
        ).toEqual([]);
        expect(
          session.notifications.filter((message) => message.includes("inbound messages are back"))
        ).toEqual([]);
        // But operator logs trace every outage (boot + 2 flaps = 3 of each).
        expect(logged.filter((line) => line.includes("receives nothing"))).toHaveLength(3);
        expect(logged.filter((line) => line.includes("receives again"))).toHaveLength(3);
        await session.stop();
      });
    })
  );

  test(
    "a session switched to starts a new outage episode; neither session's non-github_withheld outage produces cards or pane notices",
    inRow(async () => {
      const logged: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: this session receives ")) logged.push(entry.message);
      });
      const refusal = { status: 503, reason: "consumer_error" } as const;
      await onPassClock(async (clock) => {
        let host = SESSION;
        const session = await bootConsumer("consumer-refused-new-session", {
          clock,
          hostSessionID: () => host,
        });
        const start = clock.now();
        const at = (minute: number) => clock.advance(start + minute * 60_000 - clock.now());
        await at(5);
        // First session's outage and restore.
        const logBefore = logged.length;
        session.refuse(refusal);
        await session.tick(clock);
        await clock.steppingUntil(
          "the first session's outage logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        session.accept();
        await session.tick(clock);
        // R3: no cards for non-github_withheld.
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);

        await at(10);
        host = "ses_second";
        const base = sessionContext(host);
        const notes: string[] = [];
        const second = {
          ...base,
          sessionManager: { ...base.sessionManager, getBranch: () => [], getEntries: () => [] },
          setInterval: () => undefined,
          isIdle: () => true,
          hasPendingMessages: () => false,
          ui: { ...base.ui, notify: (message: string) => notes.push(message) },
        };
        const registered = session.registrations.length;
        await clock.stepping(
          "the switch",
          Promise.resolve(
            session.fixture.handlers.get("session_switch")?.({ reason: "new" }, second)
          ),
          60_000,
          100
        );
        await clock.steppingUntil(
          "the new session's registration",
          () => session.registrations.length > registered,
          60_000,
          100
        );
        await at(20);
        const logBefore2 = logged.length;
        session.refuse(refusal);
        await session.tick(clock);
        await clock.steppingUntil(
          "the new session's outage logged",
          () => logged.length > logBefore2,
          60_000,
          100
        );

        // R3: still no cards for either session.
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        // No pane notifications.
        expect(
          [...session.notifications, ...notes].filter((message) =>
            message.includes("inbound messages are")
          )
        ).toEqual([]);
        await session.stop();
        stopSink();
      });
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a 503 repositories_unknown sends one github_withheld notice via sendNotice with no restored card, and the accepted registration logs the restore",
    inRow(async () => {
      const logged: string[] = [];
      const stopSink = logger.registerLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(`${entry.level} ${entry.message}`);
      });
      const error =
        "the repositories of PRIV's issues could not be read, so no GitHub topic is followed now; register again shortly";
      const why = `${error} (reason: repositories_unknown)`;
      const session = await bootConsumer("consumer-repositories-unknown", {
        refuse: { status: 503, reason: "repositories_unknown", error },
      });
      const claims = /receive[sd]? (nothing|again)|inbound messages are/;
      try {
        // R3: one warning per interruption — the outage card.
        const told = session.cards("Envoy GitHub topics withheld");
        expect(told).toHaveLength(1);
        expect(told[0]?.content).toContain(why);
        expect(told[0]?.content).toContain(
          "If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it"
        );
        expect(told[0]?.content).toContain(
          "If the listener held no registration of this session, the session receives nothing until a registration is accepted."
        );
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        expect(logged).toContain(
          `warn envoy: the listener follows none of this session's GitHub topics now; the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none: ${why}`
        );

        session.accept();
        await session.tick();
        // R3: no restored card. One warning per interruption, not two.
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        // But the restore is logged for operators.
        expect(logged).toContain(
          "info envoy: the listener follows this session's GitHub topics again: a registration was accepted"
        );
        expect(session.notifications.filter((message) => claims.test(message))).toEqual([]);
        expect(logged.filter((line) => claims.test(line))).toEqual([]);
      } finally {
        await session.stop();
        stopSink();
      }
    })
  );

  test(
    "two separate github_withheld episodes produce exactly two warnings, one per interruption",
    inRow(async () => {
      const error =
        "the repositories of PRIV's issues could not be read, so no GitHub topic is followed now; register again shortly";
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(entry.message);
      });
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-github-withheld-two-episodes", {
          refuse: { status: 503, reason: "repositories_unknown", error },
          clock,
        });
        // Episode 1: one outage card.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);
        session.accept();
        await session.tick(clock);
        // No restored card.
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);
        // Still one card total.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);

        // Episode 2: refuse again.
        const logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the second refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        // Second outage card — two in total, one per interruption.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(2);
        session.accept();
        await session.tick(clock);
        // Still no restored cards.
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);
        await session.stop();
      });
    })
  );

  test(
    "a github_withheld display failure is retried by the queue at the next heartbeat and the session receives exactly one warning",
    inRow(async () => {
      const error = "repositories could not be read; register again shortly";
      let refuseNext = true;
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-github-withheld-display-failure", {
          refuse: { status: 503, reason: "repositories_unknown", error },
          clock,
          refuseCard: () => {
            if (refuseNext) {
              refuseNext = false;
              return true;
            }
            return false;
          },
        });
        // The first display was refused by the host; no card yet. The notice
        // stays in the unwritten-frames queue for retry.
        expect(session.cards("Envoy GitHub topics withheld")).toEqual([]);

        // Restore: the heartbeat fires handBackWithdrawn, the queue retries
        // the same notice, and the host accepts it this time.
        session.accept();
        await session.tick(clock);
        // The queue retried the original outage notice text.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);
        // No separate restored card — one warning per interruption.
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);
        await session.stop();
      });
    })
  );

  test(
    "a late display failure after recovery does not duplicate the warning on the next episode",
    inRow(async () => {
      const error = "repositories could not be read; register again shortly";
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(entry.message);
      });
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-github-withheld-no-dup-after-late-fail", {
          refuse: { status: 503, reason: "repositories_unknown", error },
          clock,
        });
        // Episode 1: tell fires, card sent.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);

        // Restore episode 1.
        session.accept();
        await session.tick(clock);
        // No restored card, no duplicate.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);

        // Episode 2: refuse again.
        const logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the second refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        // Exactly two cards — one per episode, no duplicates.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(2);

        // Restore episode 2.
        session.accept();
        await session.tick(clock);
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(2);
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);
        await session.stop();
      });
    })
  );

  test(
    "session A's github_withheld does not suppress session B's github_withheld warning after a switch with no recovery",
    inRow(async () => {
      const error =
        "the repositories of PRIV's issues could not be read, so no GitHub topic is followed now; register again shortly";
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(entry.message);
      });
      await onPassClock(async (clock) => {
        let host = SESSION;
        const session = await bootConsumer("consumer-github-withheld-switch-ab", {
          refuse: { status: 503, reason: "repositories_unknown", error },
          clock,
          hostSessionID: () => host,
        });
        const start = clock.now();
        const at = (minute: number) => clock.advance(start + minute * 60_000 - clock.now());

        // Session A gets github_withheld — one card.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);

        // No recovery. Switch directly to session B with refusal still active.
        // The switch triggers B's first registration, which is also refused.
        await at(5);
        host = "ses_second";
        const base = sessionContext(host);
        const second = {
          ...base,
          sessionManager: { ...base.sessionManager, getBranch: () => [], getEntries: () => [] },
          setInterval: () => undefined,
          isIdle: () => true,
          hasPendingMessages: () => false,
        };
        const registered = session.registrations.length;
        const logBefore = logged.length;
        await clock.stepping(
          "the switch",
          Promise.resolve(
            session.fixture.handlers.get("session_switch")?.({ reason: "new" }, second)
          ),
          60_000,
          100
        );
        await clock.steppingUntil(
          "session B's refused registration",
          () => session.registrations.length > registered && logged.length > logBefore,
          60_000,
          100
        );

        // Session B must get its own warning — two cards total (one per session).
        // Without the fix, githubWithheldNoticed survives the switch and
        // suppresses B's warning.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(2);
        // No restored cards (no recovery happened).
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);
        await session.stop();
      });
    })
  );

  test(
    "deep-first: refused then github_withheld — the wrapper sends one warning on recovery and resets the flag for the next episode",
    inRow(async () => {
      const error =
        "the repositories of PRIV's issues could not be read";
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(entry.message);
      });
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-deep-first-ordering", { clock });

        // Episode 1: refuse with consumer_error (depth 2) first.
        let logBefore = logged.length;
        session.refuse({ status: 503, reason: "consumer_error" });
        await session.tick(clock);
        await clock.steppingUntil(
          "the consumer_error refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        expect(session.cards("Envoy GitHub topics withheld")).toEqual([]);

        // Now refuse with repositories_unknown (depth 1). The base tracker's
        // say() suppresses tell because consumer_error is deeper. The wrapper's
        // refused() records withheld via refusalKind.
        logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the github_withheld refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        // tell was suppressed by depth — no card from tell.
        expect(session.cards("Envoy GitHub topics withheld")).toEqual([]);

        // Accept: wrapper adds github_withheld to restored list, restored fires.
        session.accept();
        await session.tick(clock);
        // The restored callback fires sendGithubWithheldOnce(ended, true).
        expect(session.cards("Envoy GitHub topics followed again")).toHaveLength(1);
        expect(session.cards("Envoy GitHub topics withheld")).toEqual([]);

        // Episode 2: refuse github_withheld again. Flag was reset by restored.
        logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the second refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        // tell fires directly (no deeper outage current) — one new card.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);
        await session.stop();
      });
    })
  );

  test(
    "shallow-first: github_withheld then refused — recovery resets the flag for the next episode",
    inRow(async () => {
      const error =
        "the repositories of PRIV's issues could not be read";
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(entry.message);
      });
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-shallow-first-ordering", { clock });

        // Episode 1: refuse github_withheld first (depth 1).
        let logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the github_withheld refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        // tell fires for github_withheld — one card.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);

        // Now refuse with consumer_error (deeper). This overrides in base tracker.
        logBefore = logged.length;
        session.refuse({ status: 503, reason: "consumer_error" });
        await session.tick(clock);
        await clock.steppingUntil(
          "the deeper refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );

        // Accept: wrapper adds github_withheld to restored, resetting the flag.
        session.accept();
        await session.tick(clock);

        // Episode 2: refuse github_withheld again. If flag was stuck, no card.
        logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the second github_withheld refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        // Two cards total: one from episode 1, one from episode 2.
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(2);
        await session.stop();
      });
    })
  );

  test(
    "deep-first with display rejection: restored sends github_withheld, host rejects, queue retries on next heartbeat",
    inRow(async () => {
      const error =
        "the repositories of PRIV's issues could not be read";
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(entry.message);
      });
      let refuseNext = true;
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-deep-first-display-rejection", {
          clock,
          refuseCard: () => {
            if (refuseNext) {
              refuseNext = false;
              return true;
            }
            return false;
          },
        });

        // Refuse with consumer_error (depth 2) first.
        let logBefore = logged.length;
        session.refuse({ status: 503, reason: "consumer_error" });
        await session.tick(clock);
        await clock.steppingUntil(
          "the consumer_error refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );

        // Then refuse with repositories_unknown (depth 1). tell suppressed.
        logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the github_withheld refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );

        // Accept: wrapper fires restored for github_withheld.
        // sendGithubWithheldOnce tries to send, but host rejects (refuseCard).
        // The notice stays in the unwritten-frames queue.
        session.accept();
        await session.tick(clock);
        expect(session.cards("Envoy GitHub topics followed again")).toEqual([]);

        // Next heartbeat: queue retries, host accepts this time.
        await session.tick(clock);
        expect(session.cards("Envoy GitHub topics followed again")).toHaveLength(1);

        // Episode 2: flag was reset by the restored callback even though
        // display was initially rejected.
        logBefore = logged.length;
        session.refuse({ status: 503, reason: "repositories_unknown", error });
        await session.tick(clock);
        await clock.steppingUntil(
          "the second refusal logged",
          () => logged.length > logBefore,
          60_000,
          100
        );
        expect(session.cards("Envoy GitHub topics withheld")).toHaveLength(1);
        await session.stop();
      });
    })
  );

  const UNRECORDED = `${BUS_UNANSWERED_PREFIX}: write the known-session record of ${SESSION}: context deadline exceeded`;

  async function refusedTick(session: {
    readonly registrations: readonly Registration[];
    readonly tick: () => Promise<void>;
  }): Promise<void> {
    const before = session.registrations.length;
    await session.tick();
    await until(
      "the tick's second attempt",
      rowProbe(() => session.registrations.length >= before + 2)
    );
    await settle();
  }

  // If this test fails because it is brittle, delete it.
  test(
    "(e) a registration answered with the bus-outage 503 shows no notice inside the bound, the session still receives, and an accepted registration clears it with none",
    inRow(async () => {
      const session = await bootConsumer("consumer-unrecorded-in-bound", {
        refuse: { status: 503, error: UNRECORDED },
      });
      const start = Date.now();
      try {
        await until(
          "the first registration's retry",
          rowProbe(() => session.registrations.length >= 2)
        );
        await settle();
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        const inbox = session.relay(1, peer("unrecorded"));
        await until(
          "the frame's done",
          rowProbe(() => session.replies(inbox).includes("done"))
        );
        expect(session.cards("evt-unrecorded")).toHaveLength(1);

        setSystemTime(new Date(start + 15_000));
        await refusedTick(session);
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);

        session.accept();
        setSystemTime(new Date(start + 30_000));
        await session.tick();
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        expect(
          session.notifications.filter((message) => message.includes("inbound messages are"))
        ).toEqual([]);
      } finally {
        setSystemTime();
        await session.stop();
      }
    })
  );

  test(
    "(e) past the bound a bus-outage 503 is logged as a registration not recorded for certain, but produces no card or pane notice",
    inRow(async () => {
      const session = await bootConsumer("consumer-unrecorded-past-bound", {
        refuse: { status: 503, error: UNRECORDED },
      });
      const start = Date.now();
      try {
        await until(
          "the first registration's retry",
          rowProbe(() => session.registrations.length >= 2)
        );
        await settle();
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 1_000));
        await refusedTick(session);
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 16_000));
        await refusedTick(session);
        // R3: no cards for non-github_withheld outages.
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);

        session.accept();
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 31_000));
        await session.tick();
        expect(session.cards("Envoy inbound restored")).toEqual([]);
      } finally {
        setSystemTime();
        await session.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "(e) the log tells a bus-outage 503 past the bound as a registration not recorded for certain, and the accepted registration is logged, but no pane or card is produced",
    inRow(async () => {
      const logged: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: ")) logged.push(`${entry.level} ${entry.message}`);
      });
      const session = await bootConsumer("consumer-unrecorded-lines", {
        refuse: { status: 503, error: UNRECORDED },
      });
      const start = Date.now();
      const claims = /receive[sd]? (nothing|again)|inbound messages are/;
      try {
        await until(
          "the first registration's retry",
          rowProbe(() => session.registrations.length >= 2)
        );
        await settle();
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 1_000));
        await refusedTick(session);
        // R3: no pane notification for non-github_withheld outages.
        expect(
          session.notifications.filter((message) =>
            message.includes("registration is not recorded")
          )
        ).toEqual([]);
        expect(logged).toContain(
          `warn envoy: this session's registration is not recorded for certain: ${UNRECORDED}`
        );

        session.accept();
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 16_000));
        await session.tick();
        // R3: no restored card for non-github_withheld outages.
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        expect(logged).toContain(
          "info envoy: the listener recorded a registration of this session"
        );
        expect(session.notifications.filter((message) => claims.test(message))).toEqual([]);
        expect(logged.filter((line) => claims.test(line))).toEqual([]);
      } finally {
        setSystemTime();
        await session.stop();
        stopSink();
      }
    })
  );

  async function heartbeatBehindHeldRegistration(query: string) {
    const session = await bootConsumer(query);
    session.hold();
    const asked = session.registrations.length;
    const navigating = session.navigate();
    await until(
      "the held registration",
      rowProbe(() => session.registrations.length > asked)
    );
    session.beat();
    await settle();
    return { session, navigating };
  }

  test(
    "(d) a session that stops while a heartbeat's registration waits behind one on the wire sends no registration after the stop began and is told nothing",
    inRow(async () => {
      const { session, navigating } = await heartbeatBehindHeldRegistration(
        "consumer-stop-behind-registration"
      );
      const notified = session.notifications.length;

      const stopping = session.stop();
      const sent = session.registrations.length;
      session.release();
      await settled("the session's stop to end", stopping);
      await settled("the session event's pass to end", Promise.resolve(navigating));
      await settle();

      expect(session.registrations).toHaveLength(sent);
      for (const notice of ["Envoy inbound unavailable", "Envoy inbound restored"]) {
        expect(session.cards(notice)).toEqual([]);
        expect(session.heldNotices(notice)).toEqual([]);
      }
      expect(session.notifications.slice(notified)).toEqual([]);
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "control: with no stop begun, a heartbeat's pass that waits behind a registration on the wire registers once that one is answered",
    inRow(async () => {
      const { session, navigating } = await heartbeatBehindHeldRegistration(
        "consumer-beat-behind-registration"
      );
      try {
        const sent = session.registrations.length;
        session.release();
        await settled("the session event's pass to end", Promise.resolve(navigating));
        await until(
          "the heartbeat's registration",
          rowProbe(() => session.registrations.length > sent)
        );
        await settle();

        expect(session.registrations).toHaveLength(sent + 1);
      } finally {
        await session.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a registration on the wire when the stop began and refused during it tells the session nothing",
    inRow(async () => {
      const session = await bootConsumer("consumer-stop-refused-on-wire");
      session.hold();
      const asked = session.registrations.length;
      const navigating = session.navigate();
      await until(
        "the held registration",
        rowProbe(() => session.registrations.length > asked)
      );
      const notified = session.notifications.length;

      const stopping = session.stop();
      session.refuse({ status: 409, reason: "not_requested" });
      session.release();
      await settled("the session's stop to end", stopping);
      await settled("the session event's pass to end", Promise.resolve(navigating));
      await settle();

      expect(session.cards("Envoy inbound unavailable")).toEqual([]);
      expect(session.heldNotices("Envoy inbound unavailable")).toEqual([]);
      expect(session.notifications.slice(notified)).toEqual([]);
    })
  );

  test(
    "control: a refusal while the host is not settled holds no notice for non-github_withheld outages",
    inRow(async () => {
      const session = await bootConsumer("consumer-refused-unsettled", {
        refuse: { status: 409, reason: "not_requested" },
        turn: "streaming",
      });
      try {
        // R3: no notices for non-github_withheld outages.
        expect(session.heldNotices("Envoy inbound unavailable")).toEqual([]);
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
      } finally {
        await session.stop();
      }
    })
  );
});
