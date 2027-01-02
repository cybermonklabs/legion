import { describe, expect, test } from "bun:test";
import { legacyDispatchIssueSubject } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { settled, until } from "@legion/test-fixtures/wait";
import { REPLAY_NOTICE_ENTRY, REPLAY_STATE_ENTRY } from "../src/missed-messages";
import {
  bootConsumer,
  type InterestEntry,
  interestEntry,
  peer,
  RELAY,
  removal,
  SESSION,
  STREAM,
} from "../test/consumer-delivery-session";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  rowLogSink,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  settle,
  targetedDispatchEnvelope,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  busOutageAnswer,
  inRow,
  natsState,
  response,
  responseWithRegistration,
  type SubscriptionControls,
  standInFetch,
} from "../test/listener-stand-in";
import { followsIn, positionsIn, recordEntry } from "../test/stored-records";

useExtensionHarness();

describe("consumer delivery", () => {
  // If this test fails because it is brittle, delete it.
  test(
    "subscribes the relay subject before it registers, and every registration asks for consumer delivery",
    inRow(async () => {
      const session = await bootConsumer("consumer-registration");

      const [first] = session.registrations;
      expect(first?.relaySubscribed).toBe(true);
      expect(first?.delivery?.consumer).toBe(true);
      expect(first?.delivery?.epoch).toEqual(expect.any(String));
      expect(first?.delivery?.resume).toBeUndefined();

      const inbox = session.relay(7, peer("registration"));
      await until(
        "the frame's done",
        rowProbe(() => session.replies(inbox).includes("done"))
      );
      await session.tick();

      const renewed = session.registrations.at(-1);
      expect(renewed?.delivery?.epoch).toBe(first?.delivery?.epoch ?? "");
      expect(renewed?.delivery?.resume).toEqual({ stream_id: STREAM, seq: 7 });
      expect(session.registrations.map((registration) => registration.delivery?.consumer)).toEqual(
        session.registrations.map(() => true)
      );
    })
  );

  test(
    "a relay subject whose connection closes under its round trip is closed, and the next tick opens it",
    inRow(async () => {
      natsState.failFlushClosesConnection = true;
      natsState.failFlushOnSubject = RELAY;
      const session = await bootConsumer("relay-flush-fails", { withoutRelay: true });
      natsState.failFlushClosesConnection = false;
      try {
        expect(natsState.controls.get(RELAY)?.active() ?? false).toBe(false);
        expect(session.registrations).toEqual([]);

        await session.tick();
        expect(natsState.controls.get(RELAY)?.active()).toBe(true);
        expect(session.registrations.at(-1)?.relaySubscribed).toBe(true);
        expect(session.registrations.at(-1)?.delivery?.consumer).toBe(true);
      } finally {
        await session.stop();
      }
    })
  );

  test(
    "answers received before any host work and done only once each card is written, in stream order",
    inRow(async () => {
      const session = await bootConsumer("consumer-order", { turn: "streaming" });

      await onPassClock(async (clock) => {
        const inboxes = [1, 2, 3].map((seq) => session.relay(seq, peer(`order-${seq}`)));
        await clock.hold("the third frame's card", () => session.cards("evt-order-3").length > 0);

        for (const [index, inbox] of inboxes.entries()) {
          expect(session.replies(inbox)).toEqual(["received"]);
          expect(session.events.indexOf(`${inbox} received`)).toBeLessThan(
            session.events.indexOf(`handed evt-order-${index + 1}`)
          );
        }
        expect(
          session.events
            .filter((event) => event.startsWith("handed "))
            .map((event) => event.slice(7))
        ).toEqual(["evt-order-1", "evt-order-2", "evt-order-3"]);

        await clock.run("the take", session.take());

        for (const [index, inbox] of inboxes.entries()) {
          expect(session.replies(inbox)).toEqual(["received", "done"]);
          expect(session.events.indexOf(`written evt-order-${index + 1}`)).toBeLessThan(
            session.events.indexOf(`${inbox} done`)
          );
        }
      });
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a frame written before a restart and relayed again after it is answered done and not shown again",
    inRow(async () => {
      const first = await bootConsumer("consumer-restart-a");
      const frame = peer("restart");
      const before = first.relay(4, frame);
      await until(
        "the first copy's done",
        rowProbe(() => first.replies(before).includes("done"))
      );
      await first.stop();

      const second = await bootConsumer("consumer-restart-b", { entries: first.entries() });
      expect(second.registrations[0]?.delivery?.resume).toEqual({ stream_id: STREAM, seq: 4 });
      const again = second.relay(4, frame, { delivered: 2 });
      await until(
        "the second copy's done",
        rowProbe(() => second.replies(again).includes("done"))
      );

      expect(second.replies(again)).toEqual(["received", "done"]);
      expect(first.cards("evt-restart")).toHaveLength(1);
      expect(second.cards("evt-restart")).toHaveLength(0);
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "the session file carries the follows map only when it changes or a topic is followed again, and either shape restores",
    inRow(async () => {
      const issueTopic = legacyDispatchIssueSubject("INFRA-7", ">");

      const first = await bootConsumer("consumer-follows-a");
      await first.follow(issueTopic);
      await settle();
      const inbox = first.relay(4, peer("follows"));
      await until(
        "the frame's done",
        rowProbe(() => first.replies(inbox).includes("done"))
      );

      const states = positionsIn(first.fixture.entries);
      const [saved, ...others] = states.filter((state) => "follows" in state);
      expect(saved?.follows).toEqual({
        [issueTopic]: expect.any(Number),
        [issueTopic.slice(0, -2)]: expect.any(Number),
      });
      expect(others).toEqual([]);
      expect(states.at(-1)).toEqual({ consumer: STREAM, sequence: 4 });
      await first.stop();

      const whole = {
        type: "custom",
        customType: "envoy-consumer-state",
        data: { session_id: SESSION, resume: { stream_id: STREAM, seq: 9 }, follows: {} },
      };
      const second = await bootConsumer("consumer-follows-b", { entries: [whole] });
      expect(second.registrations[0]?.delivery?.resume).toEqual({ stream_id: STREAM, seq: 9 });
      await second.stop();

      const third = await bootConsumer("consumer-follows-c", { entries: first.entries() });
      expect(third.registrations[0]?.delivery?.resume).toEqual({ stream_id: STREAM, seq: 4 });
      await third.follow(issueTopic);
      await settle();
      expect(positionsIn(third.fixture.entries).filter((state) => "follows" in state)).toEqual([
        { consumer: STREAM, sequence: 4, follows: saved?.follows },
      ]);
    })
  );

  test(
    "appends no ledger state of this session to the conversation the host moved to",
    inRow(async () => {
      const kept = legacyDispatchIssueSubject("INFRA-812", ">");
      let live = SESSION;
      const session = await bootConsumer("consumer-state-not-carried", {
        hostSessionID: () => live,
      });

      await session.follow(kept);
      await settle();
      expect(followsIn(session.fixture.entries)?.topics).toContain(kept);

      const mark = session.fixture.entries.length;
      live = "ses_after_state";
      await session.follow("notifications.team.moved-to");
      await settle();

      expect(session.registrations.at(-1)?.topics).toContain("notifications.team.moved-to");
      const appended = session.fixture.entries.slice(mark);
      expect(followsIn(appended)).toBeUndefined();
      expect(JSON.stringify(appended)).not.toContain(kept);
      expect(JSON.stringify(appended)).not.toContain("notifications.team.moved-to");
    })
  );

  test(
    "holds exactly its relay subject and its agent-stream control subject, and no other",
    inRow(async () => {
      const session = await bootConsumer("consumer-subscription-set");
      await session.follow(legacyDispatchIssueSubject("INFRA-771", ">"));
      await session.follow("notifications.team.alpha");
      await settle();
      await session.tick();

      expect(session.registrations.at(-1)?.topics).toContain("notifications.team.alpha");
      expect(session.subscriptions()).toEqual([`agentstream.${SESSION}.control`, RELAY]);
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "a connection probe on the relay subject is answered, follows a session-id change, and the relay subscription closes when the session moves or shuts down",
    inRow(async () => {
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?connection-probe");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      let inboxes = 0;
      const probe = async (
        controls: SubscriptionControls | undefined
      ): Promise<readonly string[]> => {
        if (controls === undefined) throw new Error("that relay subject was never subscribed");
        inboxes += 1;
        const inbox = `_INBOX.probe.${inboxes}`;
        controls.push("", inbox, { [RelayHeader.probe]: "1" });
        await settle();
        return natsState.published
          .filter((published) => published.subject === inbox)
          .map((published) => new TextDecoder().decode(published.data));
      };
      const consumerStates = () => JSON.stringify(positionsIn(fixture.entries));
      const cards = () =>
        fixture.deliveries.filter((delivery) => delivery.customType === "envoy-message");
      const first = "ses_probe_first";
      const next = "ses_probe_next";
      const firstContext = sessionContext(first);
      const stop = rowSessionShutdown(fixture, sessionContext(next));

      await fixture.handlers.get("session_start")?.({}, firstContext);
      await until(
        "the first session's relay subject",
        rowProbe(() => natsState.controls.get(deliverSubject(first))?.active() === true)
      );
      const firstRelay = natsState.controls.get(deliverSubject(first));
      const states = consumerStates();
      expect(await probe(firstRelay)).toEqual(["done"]);
      expect(cards()).toEqual([]);
      expect(consumerStates()).toBe(states);

      await fixture.handlers.get("session_switch")?.({}, sessionContext(next));
      await until(
        "the new session's relay subject",
        rowProbe(() => natsState.controls.get(deliverSubject(next))?.active() === true)
      );
      const shown = cards().length;
      expect(firstRelay?.active()).toBe(false);
      const nextRelay = natsState.controls.get(deliverSubject(next));
      expect(await probe(nextRelay)).toEqual(["done"]);

      nextRelay?.end();
      await settle();
      await until(
        "the relay subject subscribed again",
        rowProbe(() => natsState.controls.get(deliverSubject(next)) !== nextRelay)
      );
      const reopened = natsState.controls.get(deliverSubject(next));
      expect(await probe(reopened)).toEqual(["done"]);

      await stop();
      expect(reopened?.active()).toBe(false);
      expect(cards()).toHaveLength(shown);
    })
  );

  test(
    "a NATS reconnect begins a new epoch and registers it at once",
    inRow(async () => {
      const session = await bootConsumer("consumer-reconnect");
      const before = session.registrations.at(-1)?.delivery?.epoch;

      await session.reconnect();

      const after = session.registrations.at(-1)?.delivery?.epoch;
      expect(after).toEqual(expect.any(String));
      expect(after).not.toBe(before);
    })
  );

  test(
    "a gap the registration answers is a notice held until the host is settled, held again after a restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-gap-a", { gap: true, turn: "streaming" });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(0);
      await first.stop();

      const second = await bootConsumer("consumer-gap-b", { entries: first.entries() });
      await second.tick();

      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
      await second.tick();
      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
    })
  );

  test(
    "a gap notice lost to losesRow is retold after restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-losesrow-a", {
        gap: true,
        losesRow: (message) => message.content.includes("no longer holds some messages"),
      });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(1);
      await first.stop();

      const second = await bootConsumer("consumer-losesrow-b", { entries: first.entries() });
      await second.tick();

      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
    })
  );

  test(
    "a gap notice lost to refuseEntry on REPLAY_NOTICE_ENTRY is retold after restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-refuseentry-a", {
        gap: true,
        turn: "streaming",
        refuseEntry: (customType) => customType === REPLAY_NOTICE_ENTRY,
      });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(0);
      await first.stop();

      const second = await bootConsumer("consumer-refuseentry-b", { entries: first.entries() });
      await second.tick();

      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
    })
  );

  test(
    "a gap notice lost to losesRow is retold after heartbeat and restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-losesrow-beat-a", {
        gap: true,
        losesRow: (message) => message.content.includes("no longer holds some messages"),
      });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(1);
      await first.tick();
      await first.stop();

      const second = await bootConsumer("consumer-losesrow-beat-b", { entries: first.entries() });
      await second.tick();

      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
    })
  );

  test(
    "a gap notice lost to refuseEntry survives heartbeat and retells after restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-refuseentry-beat-a", {
        gap: true,
        turn: "streaming",
        refuseEntry: (customType) => customType === REPLAY_NOTICE_ENTRY,
      });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(0);
      await first.tick();
      await first.stop();

      const second = await bootConsumer("consumer-refuseentry-beat-b", {
        entries: first.entries(),
      });
      await second.tick();

      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
    })
  );

  test(
    "a saved gap notice is not duplicated after heartbeat and restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-saved-beat-a", { gap: true });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(1);
      await first.tick();
      await first.stop();

      const second = await bootConsumer("consumer-saved-beat-b", { entries: first.entries() });
      await second.tick();

      expect(gapNotices(second.fixture.deliveries)).toHaveLength(0);
    })
  );

  test(
    "a lost new gap after a prior gap card is retold after restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-prior-gap-a", { gap: true });
      expect(gapNotices(first.fixture.deliveries)).toHaveLength(1);
      await first.stop();

      const second = await bootConsumer("consumer-prior-gap-b", {
        gap: true,
        entries: first.entries(),
        losesRow: (message) => message.content.includes("no longer holds some messages"),
      });
      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
      await second.stop();

      const third = await bootConsumer("consumer-prior-gap-c", { entries: second.entries() });
      await third.tick();

      expect(gapNotices(third.fixture.deliveries)).toHaveLength(1);
    })
  );

  test(
    "a lost new gap after an unrelated localNotice card is retold after restart",
    inRow(async () => {
      const gapNotices = (deliveries: readonly { readonly content: string }[]) =>
        deliveries.filter((delivery) => delivery.content.includes("no longer holds some messages"));
      const first = await bootConsumer("consumer-unrelated-a", { gap: false });
      await first.stop();
      const unrelatedCard = {
        type: "custom_message",
        customType: "envoy-message",
        content: "unrelated notice",
        details: { localNotice: true, noticeId: "old-id" },
      };

      const second = await bootConsumer("consumer-unrelated-b", {
        gap: true,
        entries: [...first.entries(), unrelatedCard],
        losesRow: (message) => message.content.includes("no longer holds some messages"),
      });
      expect(gapNotices(second.fixture.deliveries)).toHaveLength(1);
      await second.stop();

      const third = await bootConsumer("consumer-unrelated-c", { entries: second.entries() });
      await third.tick();

      expect(gapNotices(third.fixture.deliveries)).toHaveLength(1);
    })
  );

  for (const [name, turn, refused, stream] of [
    ["held in a running turn is stored, so the new stream is saved with it", "streaming", "", 2],
    [
      "held in a running turn that the session file refused leaves the old stream saved",
      "streaming",
      REPLAY_NOTICE_ENTRY,
      1,
    ],
    ["handed to an idle host leaves the old stream saved", "idle", "", 1],
  ] as const) {
    test(
      `a notice of a new stream ${name}`,
      inRow(async () => {
        const session = await bootConsumer(`stream-notice-${turn}-${refused}`, {
          turn,
          refuseEntry: (customType) => customType === refused,
        });
        const place = () => {
          const position = positionsIn(session.entries()).at(-1);
          return position && { stream_id: position.consumer, seq: position.sequence };
        };
        const done = (inbox: string) =>
          until(
            "the frame's done",
            rowProbe(() => session.replies(inbox).includes("done"))
          );
        const first = session.relay(1, peer("before"));
        await settle();
        await session.take();
        await done(first);
        expect(place()).toEqual({ stream_id: STREAM, seq: 1 });

        await done(session.relay(1, peer("before"), { streamID: "stream-2" }));
        await settle();

        const told = [...session.fixture.deliveries, ...session.heldNotices("was recreated")];
        expect(JSON.stringify(told).includes("was recreated")).toBe(refused === "");
        expect(place()).toEqual({ stream_id: `stream-${stream}`, seq: 1 });
      })
    );
  }

  // If this test fails because it is brittle, delete it.
  test(
    "a relayed subscription removal registers the session again without the topic, and stops taking its frames",
    inRow(async () => {
      const issueTopic = legacyDispatchIssueSubject("INFRA-9", ">");
      const issueSubject = legacyDispatchIssueSubject("INFRA-9", "issue.updated");
      const session = await bootConsumer("consumer-removal");
      await session.follow(issueTopic);
      await settle();
      expect(session.registrations.at(-1)?.topics).toContain(issueTopic);
      const followed = session.registrations.length;

      session.relay(1, removal("INFRA-9", issueTopic));
      await until(
        "the registration without it",
        rowProbe(() => session.registrations.length > followed)
      );
      expect(session.registrations.at(-1)?.topics).not.toContain(issueTopic);

      const late = JSON.stringify({ ...JSON.parse(peer("after-removal")), topic: issueSubject });
      const inbox = session.relay(2, late, { subject: issueSubject });
      await until(
        "the unfollowed frame's done",
        rowProbe(() => session.replies(inbox).includes("done"))
      );
      expect(session.cards("evt-after-removal")).toHaveLength(0);
    })
  );

  test(
    "an unsubscribe is reported to Dispatch once the listener took the topic out",
    inRow(async () => {
      const issueTopic = legacyDispatchIssueSubject("INFRA-9", ">");
      const steps: string[] = [];
      const session = await bootConsumer("consumer-removal-report", {
        unsubscribe: () => {
          steps.push("unfollowed");
          return new Response("{}", { headers: { "Content-Type": "application/json" } });
        },
        dispatch: (url, init) => {
          const report = /\/unsubscribe-requests\/([^/]+)\/report$/.exec(url.pathname);
          if (report === null) return undefined;
          steps.push(`reported ${report[1]}`);
          const key = new Headers(init?.headers).get("Idempotency-Key") ?? "";
          return new Response(null, { status: 204, headers: { "Idempotency-Key": key } });
        },
      });
      await session.follow(issueTopic);
      await settle();
      session.relay(1, removal("INFRA-9", issueTopic));
      await until(
        "the report",
        rowProbe(() => steps.some((step) => step.startsWith("reported")))
      );
      expect(steps).toEqual(["unfollowed", "reported dispatch-INFRA-9"]);
      expect(session.registrations.at(-1)?.topics).not.toContain(issueTopic);
    })
  );

  for (const [name, answer, uncertain] of [
    ["bus outage", () => busOutageAnswer(503), true],
    ["server error", () => busOutageAnswer(500), false],
    [
      "network failure",
      (): Response => {
        throw new TypeError("fetch failed");
      },
      false,
    ],
  ] as const) {
    test(
      `warns after failing to remove a subscription: ${name}`,
      inRow(async () => {
        const issue = "INFRA-30";
        const topic = legacyDispatchIssueSubject(issue, ">");
        let attempted = false;
        const warning = Promise.withResolvers<{ message: string; context?: unknown }>();
        const stopSink = rowLogSink((entry) => {
          if (entry.level === "warn" && entry.message.includes("subscription removal")) {
            warning.resolve(entry);
          }
        });
        try {
          const session = await bootConsumer(`consumer-removal-${encodeURIComponent(name)}`, {
            unsubscribe: () => {
              attempted = true;
              return answer();
            },
          });
          await session.follow(topic);
          expect(session.registrations.at(-1)?.topics).toContain(topic);
          session.relay(1, removal(issue, topic));
          const logged = await settled("the subscription removal warning", warning.promise);

          expect(attempted).toBe(true);
          expect(logged.context).toMatchObject({ topics: expect.arrayContaining([topic]) });
          if (uncertain) {
            expect(logged.message).toContain("message bus did not answer");
            expect(logged.message).toContain("next registration");
          } else {
            expect(logged.message).toContain("not taken out of the registry");
          }
        } finally {
          stopSink();
        }
      })
    );
  }

  async function unfollowRefused(
    session: {
      readonly unfollow: (
        topics: readonly string[]
      ) => Promise<{ readonly details?: unknown } | undefined> | undefined;
    },
    registry: InterestEntry,
    topics: readonly string[]
  ) {
    registry.refusing = true;
    const answer = await session.unfollow(topics);
    registry.refusing = false;
    expect(answer?.details).toMatchObject({ registration_error: expect.any(String) });
    return answer;
  }

  test(
    "a resume releases a topic the person unfollowed whose release failed, and does not follow it again",
    inRow(async () => {
      const base = "notifications.dispatch.issue.INFRA-557";
      const topic = `${base}.>`;
      const registry = interestEntry();
      const first = await bootConsumer("resume-releases-a", { registry });
      await first.follow(topic);
      await settle();
      await unfollowRefused(first, registry, [topic]);
      expect([...registry.topics]).toEqual(expect.arrayContaining([topic, base]));
      await first.stop();

      const second = await bootConsumer("resume-releases-b", {
        registry,
        entries: first.entries(),
      });
      expect(second.registrations.at(-1)?.topics).not.toContain(topic);
      expect(second.registrations.at(-1)?.topics).not.toContain(base);
      expect([...registry.topics]).not.toContain(topic);
      expect([...registry.topics]).not.toContain(base);
      expect(followsIn(second.fixture.entries)).not.toHaveProperty("unfollowed");
    })
  );

  test(
    "a resume releases a topic whose follow was never saved, together with the topic the person unfollowed",
    inRow(async () => {
      const unfollowed = "notifications.team.alpha";
      const unwritten = "notifications.team.deploys";
      const registry = interestEntry();
      let refusingState = false;
      const first = await bootConsumer("resume-unwritten-a", {
        registry,
        refuseEntry: (customType, data) =>
          refusingState && followsIn([{ type: "custom", customType, data }]) !== undefined,
      });
      await first.follow(unfollowed);
      await settle();
      await unfollowRefused(first, registry, [unfollowed]);
      refusingState = true;
      const following = first.follow(unwritten);
      await until(
        "the listener's row to name the topic",
        rowProbe(() => registry.topics.has(unwritten))
      );
      await settle();
      expect(followsIn(first.fixture.entries)?.topics).not.toContain(unwritten);
      await first.stop();
      await following;

      const releasesBefore = registry.releases.length;
      const second = await bootConsumer("resume-unwritten-b", {
        registry,
        entries: first.entries(),
      });
      for (const topic of [unwritten, unfollowed]) {
        expect(second.registrations.at(-1)?.topics).not.toContain(topic);
        expect([...registry.topics]).not.toContain(topic);
      }
      expect(registry.releases.slice(releasesBefore).flat().sort()).toEqual([
        unfollowed,
        unwritten,
      ]);
    })
  );

  test(
    "a resume trusts the saved follows and releases what else the listener's row holds, but no private address",
    inRow(async () => {
      const saved = "notifications.team.alpha";
      const putBack = "notifications.team.deploys";
      const privateTopics = [
        "notifications.agent.ses_someone_else",
        "notifications.role._.reviewer",
      ];
      const registry = interestEntry();
      const first = await bootConsumer("resume-row-only-a", { registry });
      await first.follow(saved);
      await settle();
      await first.stop();
      for (const topic of [putBack, ...privateTopics]) registry.topics.add(topic);

      const second = await bootConsumer("resume-row-only-b", {
        registry,
        entries: first.entries(),
      });
      const registered = second.registrations.at(-1)?.topics;
      expect(registered).toContain(saved);
      for (const topic of [putBack, ...privateTopics]) expect(registered).not.toContain(topic);
      expect(registry.releases).toEqual([[putBack]]);
      expect([...registry.topics]).toEqual(expect.arrayContaining([saved, ...privateTopics]));
    })
  );

  test.each([
    ["releases a topic of an ended role whose release failed", ["notifications.team.alpha"], false],
    ["keeps such a topic that the person follows too", ["notifications.team.role-notices"], true],
    [
      "keeps such a topic that the person follows too, next to another one",
      ["notifications.team.role-notices", "notifications.team.alpha"],
      true,
    ],
    ["keeps such a topic where the session never saved a follow", [], true],
  ] as const)("a resume %s", (_, follows, stays) =>
    inRow(async () => {
      const notice = "notifications.team.role-notices";
      const registry = interestEntry();
      const dispatch = (url: URL, init?: RequestInit) => {
        if (url.pathname !== "/v1/roles/set") return undefined;
        const { role } = JSON.parse(init?.body?.toString() ?? "{}") as { readonly role: string };
        return response({
          session_id: SESSION,
          machine_id: "test",
          dir: "/tmp",
          topics: [`notifications.role.${role}`],
        });
      };
      const label = `resume-role-notice-${follows.length}-${stays}`;
      const first = await bootConsumer(`${label}-a`, { registry, dispatch });
      const [claims] = envoyPluginInterface().roleClaim.instances;
      await claims?.claim(SESSION, "alpha");
      await claims?.subscribe(SESSION, notice, undefined, "alpha");
      for (const topic of follows) await first.follow(topic);
      expect([...registry.topics]).toContain(notice);
      registry.refusing = true;
      await claims?.claim(SESSION, "beta");
      await settle();
      registry.refusing = false;
      expect([...registry.topics]).toContain(notice);
      await first.stop();

      const second = await bootConsumer(`${label}-b`, {
        registry,
        dispatch,
        entries: first.entries(),
      });
      expect(second.registrations.at(-1)?.topics.includes(notice)).toBe(stays);
      expect(registry.topics.has(notice)).toBe(stays);
    })()
  );

  test.each([
    [
      "its state line",
      {
        type: "custom",
        customType: REPLAY_STATE_ENTRY,
        data: { topics: ["notifications.team.alpha"] },
      },
    ],
    [
      "a follow record",
      recordEntry(SESSION, "follow-change", {
        operation: "replace",
        topics: ["notifications.team.alpha"],
      }),
    ],
  ])(
    "the first resume after an older plugin, which saved in %s, keeps a follow that only the listener's row holds, and the next resume takes out what came there since",
    (_, older) =>
      inRow(async () => {
        const saved = "notifications.team.alpha";
        const unsaved = "notifications.team.deploys";
        const putBack = "notifications.team.reviews";
        const registry = interestEntry();
        for (const topic of [saved, unsaved]) registry.topics.add(topic);
        const label = `resume-older-${older.customType}`;
        const first = await bootConsumer(`${label}-a`, { registry, entries: [older] });
        await settle();
        expect(first.registrations.at(-1)?.topics).toEqual(
          expect.arrayContaining([saved, unsaved])
        );
        expect(registry.releases).toEqual([]);
        await first.stop();
        registry.topics.add(putBack);

        const second = await bootConsumer(`${label}-b`, {
          registry,
          entries: first.entries(),
        });
        expect(second.registrations.at(-1)?.topics).toEqual(
          expect.arrayContaining([saved, unsaved])
        );
        expect(second.registrations.at(-1)?.topics).not.toContain(putBack);
        expect(registry.releases).toEqual([[putBack]]);
        expect([...registry.topics]).toEqual(expect.arrayContaining([saved, unsaved]));
      })()
  );

  test(
    "a resume that finds no saved follows follows what the listener's row holds",
    inRow(async () => {
      const topic = "notifications.team.deploys";
      const registry = interestEntry();
      registry.topics.add(topic);
      const session = await bootConsumer("resume-row-kept", { registry, entries: [{}] });
      expect(session.registrations.at(-1)?.topics).toContain(topic);
      expect(registry.releases).toEqual([]);
    })
  );

  test(
    "a resume follows again the base an X.> follow derived after the person unfollowed it, and releases the person's unfollow",
    inRow(async () => {
      const base = "notifications.dispatch.issue.INFRA-558";
      const wildcard = `${base}.>`;
      const unfollowed = "notifications.team.alpha";
      const registry = interestEntry();
      const first = await bootConsumer("resume-derived-a", { registry });
      await first.follow(base);
      await first.follow(unfollowed);
      await settle();
      const answer = await unfollowRefused(first, registry, [base, unfollowed]);
      expect(answer?.details).toMatchObject({ removed: [base, unfollowed] });
      await first.follow(wildcard);
      await settle();
      expect(first.registrations.at(-1)?.topics).toEqual(expect.arrayContaining([base, wildcard]));
      await first.stop();

      const releasesBefore = registry.releases.length;
      const second = await bootConsumer("resume-derived-b", {
        registry,
        entries: first.entries(),
      });
      expect(second.registrations.at(-1)?.topics).toEqual(expect.arrayContaining([base, wildcard]));
      expect([...registry.topics]).toEqual(expect.arrayContaining([base, wildcard]));
      expect(second.registrations.at(-1)?.topics).not.toContain(unfollowed);
      expect([...registry.topics]).not.toContain(unfollowed);
      expect(registry.releases.slice(releasesBefore).flat()).toEqual([unfollowed]);
    })
  );

  test(
    "a frame relayed while the host is on another session is refused as switch, which the next frame the host takes names",
    inRow(async () => {
      let live = SESSION;
      const session = await bootConsumer("consumer-refusal-switch", { hostSessionID: () => live });
      await onPassClock(async (clock) => {
        live = "ses_refusal_elsewhere";
        const refused = session.relay(1, peer("refused-moved"));
        await clock.hold("the moved frame's nak", () => session.replies(refused).includes("nak"));
        live = SESSION;
        const taken = session.relay(2, peer("taken-back"));
        await clock.hold("the next frame's done", () => session.replies(taken).includes("done"));

        expect(session.replies(refused)).toEqual(["received", "refused:switch", "nak"]);
        expect(session.replies(taken)).toEqual(["received", "refusal:taken:0:0:1:switch", "done"]);
      });
    })
  );

  for (const [left, point] of [
    ["the topic of the refused message", 11],
    ["another topic", 9],
  ] as const) {
    test(
      `once the session leaves ${left}, its saved point is ${point}`,
      inRow(async () => {
        const topic = "notifications.team.alpha";
        const other = "notifications.team.deploys";
        let live = SESSION;
        const session = await bootConsumer(`consumer-left-${point}`, { hostSessionID: () => live });
        await session.follow(topic);
        await session.follow(other);
        const saved = () => positionsIn(session.entries()).at(-1)?.sequence;
        await onPassClock(async (clock) => {
          live = "ses_elsewhere";
          const post = JSON.stringify({ ...JSON.parse(peer("refused")), topic });
          const refused = session.relay(10, post, { subject: topic });
          await clock.hold("the refused post's nak", () =>
            session.replies(refused).includes("nak")
          );
          live = SESSION;
          const taken = session.relay(11, peer("taken"));
          await clock.hold("the next message's done", () =>
            session.replies(taken).includes("done")
          );
        });
        await settle();
        expect(saved()).toBe(9);

        await session.unfollow([point === 11 ? topic : other]);
        await settle();
        expect(saved()).toBe(point);
      })
    );
  }

  // If this test fails because it is brittle, delete it.
  test(
    "a frame still held when the host switches to another session is closed as switch, its summary just before its nak",
    inRow(async () => {
      const session = await bootConsumer("consumer-refusal-close-switch", { turn: "streaming" });
      let held = "";
      await onPassClock(async (clock) => {
        held = session.relay(1, peer("held-at-switch"));
        await clock.hold(
          "the held frame's card",
          () => session.cards("evt-held-at-switch").length > 0
        );
      });
      await session.fixture.handlers.get("session_switch")?.(
        { reason: "new" },
        {
          ...sessionContext("ses_refusal_switched"),
          hasPendingMessages: () => false,
          isIdle: () => true,
        }
      );
      await until(
        "the held frame's nak",
        rowProbe(() => session.replies(held).includes("nak"))
      );

      expect(session.replies(held)).toEqual([
        "received",
        "refusal:closed:0:0:1:switch",
        "refused:switch",
        "nak",
      ]);
    })
  );

  test(
    "a frame still held when the session stops is closed as shutdown, its summary just before its nak",
    inRow(async () => {
      const session = await bootConsumer("consumer-refusal-close-shutdown", { turn: "streaming" });
      let held = "";
      await onPassClock(async (clock) => {
        held = session.relay(1, peer("held-at-stop"));
        await clock.hold(
          "the held frame's card",
          () => session.cards("evt-held-at-stop").length > 0
        );
      });
      await session.stop();

      expect(session.replies(held)).toEqual([
        "received",
        "refusal:closed:0:0:1:shutdown",
        "refused:shutdown",
        "nak",
      ]);
    })
  );

  test(
    "a person's request a controller holds back for its start turn is refused as startup_deferral, which the next frame the host takes names",
    inRow(async () => {
      const message = "11111111-1111-4111-8111-111111111111";
      const session = await bootConsumer("consumer-refusal-startup", {
        dispatch: (url) =>
          url.pathname.endsWith(`/comments/${message}`)
            ? response({
                comment: {
                  id: message,
                  body: "Delivery aside refusal-startup",
                  author: { kind: "user", id: "alice" },
                  deleted_at: null,
                  deliveries: [
                    {
                      session_id: SESSION,
                      target: "session:ses_delivery",
                      attempt: 1,
                      delivery: "aside",
                    },
                  ],
                },
                replies: [],
              })
            : undefined,
      });
      const plugin = envoyPluginInterface();
      plugin.roleClaim.controllerProcess = true;
      plugin.startupTurn = { session: SESSION, sentAt: undefined };
      await onPassClock(async (clock) => {
        const deferred = session.relay(1, targetedDispatchEnvelope("aside", "refusal-startup"));
        await clock.wait("the deferred request's nak", () =>
          session.replies(deferred).includes("nak")
        );
        plugin.startupTurn = undefined;
        const taken = session.relay(2, peer("after-startup"));
        await clock.hold("the next frame's done", () => session.replies(taken).includes("done"));

        expect(session.replies(deferred)).toEqual(["received", "refused:startup_deferral", "nak"]);
        expect(session.replies(taken)).toEqual([
          "received",
          "refusal:taken:0:0:1:startup_deferral",
          "done",
        ]);
      });
    })
  );

  test(
    "a frame whose delivery claim the host released is refused as claim_release, which the next frame the host takes names",
    inRow(async () => {
      let live = SESSION;
      const session = await bootConsumer("consumer-refusal-claim", {
        hostSessionID: () => live,
        dispatch: (url) => {
          if (!url.pathname.includes("/comments/")) return undefined;
          live = "ses_refusal_claim_elsewhere";
          return response({
            comment: { body: "Can this ship?", id: "11111111-1111-4111-8111-111111111111" },
            replies: [],
          });
        },
      });
      await onPassClock(async (clock) => {
        const released = session.relay(
          1,
          targetedDispatchEnvelope("btw", "refusal-claim", { bodyTruncated: true }),
          { delivered: 2 }
        );
        await clock.wait("the released frame's nak", () =>
          session.replies(released).includes("nak")
        );
        live = SESSION;
        const taken = session.relay(2, peer("after-claim"));
        await clock.hold("the next frame's done", () => session.replies(taken).includes("done"));

        expect(session.replies(released)).toEqual(["received", "refused:claim_release", "nak"]);
        expect(session.replies(taken)).toEqual([
          "received",
          "refusal:taken:0:0:1:claim_release",
          "done",
        ]);
      });
    })
  );
});
