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
} from "../test/extension-harness";
import { inRow, natsState } from "../test/listener-stand-in";

useExtensionHarness();

const RECEIVED_NOTHING = /receive[sd]? nothing/;

describe("consumer delivery", () => {
  for (const refusal of [
    { status: 503, reason: "no_grant" },
    { status: 409, reason: "not_requested" },
    { status: 413, reason: "too_large" },
  ] as const) {
    test(
      `a registration refused ${refusal.status} ${refusal.reason} leaves the session running with a notice naming it, the next heartbeat asks again, and the accepted registration is told once`,
      inRow(async () => {
        await onPassClock(async (clock) => {
          const session = await bootConsumer(`consumer-refused-${refusal.reason}`, {
            refuse: refusal,
            clock,
          });

          const told = session.fixture.deliveries.filter((delivery) =>
            delivery.content.includes("Envoy inbound unavailable")
          );
          expect(told).toHaveLength(1);
          expect(told[0]?.content).toContain(refusal.reason);
          expect(session.fixture.tools.map((tool) => tool.name)).toContain("envoy_send");
          expect(session.subscriptions()).toEqual([`agentstream.${SESSION}.control`, RELAY]);

          session.accept();
          await session.tick(clock);
          expect(session.cards("Envoy inbound restored")).toHaveLength(1);
          const inbox = session.relay(3, peer(`after-${refusal.reason}`));
          const answered = () => session.replies(inbox).includes("done");
          await clock.hold(
            "the done answer to the frame relayed after the accepted registration",
            answered
          );

          expect(session.cards(`evt-after-${refusal.reason}`)).toHaveLength(1);
          await session.tick(clock);
          expect(session.cards("Envoy inbound restored")).toHaveLength(1);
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
    "a session whose relay open still fails past the bound is told once, then told once that its inbound is back, and the message stored meanwhile arrives",
    inRow(async () => {
      natsState.failConnects = 99;
      const session = await bootConsumer("consumer-start-outage", { withoutRelay: true });
      const start = Date.now();
      const pastBound = start + INBOUND_FIRST_OPEN_BOUND_MS + 1_000;
      try {
        setSystemTime(new Date(pastBound));
        await session.tickWithoutNats();
        expect(session.cards("Envoy inbound unavailable")).toHaveLength(1);
        setSystemTime(new Date(pastBound + 15_000));
        await session.tickWithoutNats();
        expect(session.cards("Envoy inbound unavailable")).toHaveLength(1);
        expect(
          session.notifications.filter((message) =>
            message.includes("inbound messages are unavailable")
          )
        ).toHaveLength(1);

        natsState.failConnects = 0;
        setSystemTime(new Date(pastBound + 30_000));
        await session.tick();
        const restored = session.cards("Envoy inbound restored");
        expect(restored).toHaveLength(1);
        expect(restored[0]?.content).toMatch(RECEIVED_NOTHING);
        expect(
          session.notifications.filter((message) => message.includes("inbound messages are back"))
        ).toHaveLength(1);
        const inbox = session.relay(4, peer("stored-meanwhile"), {
          storedAt: new Date(pastBound + 5_000),
        });
        await until(
          "the frame's done",
          rowProbe(() => session.replies(inbox).includes("done"))
        );
        expect(session.cards("evt-stored-meanwhile")).toHaveLength(1);

        await session.tick();
        expect(session.cards("Envoy inbound restored")).toHaveLength(1);
        expect(session.cards("Envoy inbound unavailable")).toHaveLength(1);
      } finally {
        setSystemTime();
        await session.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "the first registration that finds no relay subject is logged at once at warn, a later one of the same outage logs nothing more, and the notice, its card and its pane note wait for the bound",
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
        expect(told()).toEqual({ cards: 1, notes: 1 });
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
    "a registration the listener refuses is told at once",
    inRow(async () => {
      const session = await bootConsumer("consumer-refused-at-once", {
        refuse: { status: 503, reason: "no_grant" },
      });

      expect(session.registrations[0]?.relaySubscribed).toBe(true);
      const told = session.cards("Envoy inbound unavailable");
      expect(told).toHaveLength(1);
      expect(told[0]?.content).toContain("no_grant");
      expect(told[0]?.content).toContain("no durable consumer");
      expect(told[0]?.content).toContain("receives none");
      expect(
        session.notifications.filter((message) =>
          message.includes("inbound messages are unavailable (")
        )
      ).toHaveLength(1);
    })
  );

  test(
    "a listener that refuses the session again and again writes its first unavailable and restored pair for the model, then one card an hour carrying the count, while the pane and the log tell every outage",
    inRow(async () => {
      const logged: string[] = [];
      rowLogSink((entry) => {
        if (entry.message.startsWith("envoy: this session receives ")) logged.push(entry.message);
      });
      const refusal = { status: 503, reason: "consumer_error" } as const;
      await onPassClock(async (clock) => {
        const session = await bootConsumer("consumer-refused-flapping", { refuse: refusal, clock });
        const start = clock.now();
        const shown = (text: string) =>
          session.notifications.filter((message) => message.includes(text)).length;
        const told = () => ({
          unavailableCards: session.cards("Envoy inbound unavailable").length,
          restoredCards: session.cards("Envoy inbound restored").length,
          unavailableShown: shown("inbound messages are unavailable"),
          restoredShown: shown("inbound messages are back"),
          logged: logged.length,
        });
        const flapAt = async (minute: number) => {
          await clock.advance(start + minute * 60_000 - clock.now());
          const before = told().unavailableShown;
          session.refuse(refusal);
          await session.tick(clock);
          await clock.steppingUntil(
            "the refusal told",
            () => told().unavailableShown > before,
            60_000,
            100
          );
          session.accept();
          await session.tick(clock);
          await clock.steppingUntil(
            "the restore told",
            () => told().restoredShown > before,
            60_000,
            100
          );
        };
        session.accept();
        await session.tick(clock);
        await flapAt(10);
        await flapAt(59);
        expect(told()).toEqual({
          unavailableCards: 1,
          restoredCards: 1,
          unavailableShown: 3,
          restoredShown: 3,
          logged: 6,
        });

        await flapAt(61);
        expect(told()).toEqual({
          unavailableCards: 2,
          restoredCards: 2,
          unavailableShown: 4,
          restoredShown: 4,
          logged: 8,
        });
        expect(session.cards("Envoy inbound unavailable")[1]?.content).toContain(
          `Inbound was unavailable 4 times since ${new Date(start).toISOString().slice(0, 16)}Z`
        );
        await session.stop();
      });
    })
  );

  test(
    "a session switched to inside the hour of the session before's card has its own first outage written for the model",
    inRow(async () => {
      const refusal = { status: 503, reason: "consumer_error" } as const;
      await onPassClock(async (clock) => {
        let host = SESSION;
        const session = await bootConsumer("consumer-refused-new-session", {
          clock,
          hostSessionID: () => host,
        });
        const start = clock.now();
        const at = (minute: number) => clock.advance(start + minute * 60_000 - clock.now());
        const notes: string[] = [];
        const shown = () =>
          [...session.notifications, ...notes].filter((message) =>
            message.includes("inbound messages are")
          ).length;
        const told = async (what: string) => {
          const before = shown();
          await session.tick(clock);
          await clock.steppingUntil(what, () => shown() > before, 60_000, 100);
        };
        await at(5);
        session.refuse(refusal);
        await told("the first session's outage");
        session.accept();
        await told("the first session's restore");
        expect(session.cards("Envoy inbound unavailable")).toHaveLength(1);

        await at(10);
        host = "ses_second";
        const base = sessionContext(host);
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
        session.refuse(refusal);
        await told("the new session's outage");

        const cards = session.cards("Envoy inbound unavailable");
        expect(cards).toHaveLength(2);
        expect(cards[1]?.content).not.toContain("times since");
        await session.stop();
      });
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a 503 repositories_unknown is told at once as GitHub topics withheld in the card, the pane and the log, each with what the session receives where the listener held its registration and where it held none, and the accepted registration after it as GitHub topics followed again",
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
        expect(session.notifications).toContain(
          `envoy: GitHub messages are withheld (${why}); other messages still arrive if the listener already held this session's registration, and none arrive until a registration is accepted if it held none; registering again every heartbeat`
        );
        expect(logged).toContain(
          `warn envoy: the listener follows none of this session's GitHub topics now; the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none: ${why}`
        );

        session.accept();
        await session.tick();
        const restored = session.cards("Envoy GitHub topics followed again");
        expect(restored).toHaveLength(1);
        expect(restored[0]?.content).toContain("it follows this session's GitHub topics again");
        expect(session.cards("Envoy inbound restored")).toEqual([]);
        expect(session.notifications).toContain(
          "envoy: the listener follows this session's GitHub topics again"
        );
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
    "(e) past the bound a bus-outage 503 is told once, as a registration not recorded for certain, and the accepted registration after it says inbound is back",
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
        const told = session.cards("Envoy inbound unavailable");
        expect(told).toHaveLength(1);
        expect(told[0]?.content).toContain("write the known-session record");
        expect(told[0]?.content).toMatch(/not record/i);
        expect(told[0]?.content).not.toContain("no durable consumer");
        expect(told[0]?.content).not.toContain("receives none");

        session.accept();
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 31_000));
        await session.tick();
        expect(session.cards("Envoy inbound restored")).toHaveLength(1);
      } finally {
        setSystemTime();
        await session.stop();
      }
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "(e) the pane and the log tell a bus-outage 503 past the bound as a registration not recorded for certain, and the accepted registration after it as one the listener recorded",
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
        expect(session.notifications).toContain(
          `envoy: this session's registration is not recorded for certain (${UNRECORDED}), and the session registers again at every heartbeat`
        );
        expect(logged).toContain(
          `warn envoy: this session's registration is not recorded for certain: ${UNRECORDED}`
        );

        session.accept();
        setSystemTime(new Date(start + INBOUND_FIRST_OPEN_BOUND_MS + 16_000));
        await session.tick();
        const restored = session.cards("Envoy inbound restored");
        expect(restored).toHaveLength(1);
        expect(restored[0]?.content).toContain(
          "The listener recorded a registration of this session"
        );
        expect(restored[0]?.content).not.toMatch(RECEIVED_NOTHING);
        expect(session.notifications).toContain(
          "envoy: the listener recorded a registration of this session"
        );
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
    "control: a refusal told while the host is not settled holds its notice",
    inRow(async () => {
      const session = await bootConsumer("consumer-refused-unsettled", {
        refuse: { status: 409, reason: "not_requested" },
        turn: "streaming",
      });
      try {
        expect(session.heldNotices("Envoy inbound unavailable")).toHaveLength(1);
        expect(session.cards("Envoy inbound unavailable")).toEqual([]);
      } finally {
        await session.stop();
      }
    })
  );
});
