import { describe, expect, test } from "bun:test";
import { legacyDispatchIssueSubject } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { settled, until } from "@legion/test-fixtures/wait";
import { consumerSnapshot, REPLAY_NOTICE_ENTRY, REPLAY_STATE_ENTRY } from "../src/missed-messages";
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
    "the session file carries the follows map only when it changes, and either shape restores",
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

      const states = first.fixture.entries
        .filter((entry) => entry.customType === "envoy-consumer-state")
        .map((entry) => entry.data as Record<string, unknown>);
      expect(states.filter((state) => "follows" in state)).toHaveLength(1);
      expect(states.at(-1)).toEqual({ session_id: SESSION, resume: { stream_id: STREAM, seq: 4 } });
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
      expect(
        third.fixture.entries
          .filter((entry) => entry.customType === "envoy-consumer-state")
          .map((entry) => entry.data as Record<string, unknown>)
          .filter((state) => "follows" in state)
      ).toEqual([]);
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
      const ledgerStates = () =>
        session.fixture.entries.filter((entry) => entry.customType === REPLAY_STATE_ENTRY);

      await session.follow(kept);
      await settle();
      expect(JSON.stringify(ledgerStates())).toContain(kept);

      const mark = session.fixture.entries.length;
      live = "ses_after_state";
      await session.follow("notifications.team.moved-to");
      await settle();

      expect(session.registrations.at(-1)?.topics).toContain("notifications.team.moved-to");
      const appended = session.fixture.entries.slice(mark);
      expect(appended.filter((entry) => entry.customType === REPLAY_STATE_ENTRY)).toEqual([]);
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
      const consumerStates = () =>
        JSON.stringify(
          fixture.entries.filter((entry) => entry.customType === "envoy-consumer-state")
        );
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
        const place = () => consumerSnapshot(session.entries(), SESSION)?.resume;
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
    expect(answer?.details).toMatchObject({ registrationError: expect.any(String) });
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
      const states = second.fixture.entries.filter(
        (entry) => entry.customType === REPLAY_STATE_ENTRY
      );
      expect(states.at(-1)?.data).not.toHaveProperty("unfollowed");
    })
  );

  test(
    "a resume follows again a topic whose follow the ledger never wrote, and releases the person's unfollow",
    inRow(async () => {
      const unfollowed = "notifications.team.alpha";
      const unwritten = "notifications.team.deploys";
      const registry = interestEntry();
      let refusingState = false;
      const first = await bootConsumer("resume-unwritten-a", {
        registry,
        refuseEntry: (customType) => refusingState && customType === REPLAY_STATE_ENTRY,
      });
      await first.follow(unfollowed);
      await settle();
      await unfollowRefused(first, registry, [unfollowed]);
      refusingState = true;
      await first.follow(unwritten);
      await settle();
      expect([...registry.topics]).toContain(unwritten);
      const states = first.fixture.entries.filter(
        (entry) => entry.customType === REPLAY_STATE_ENTRY
      );
      expect(JSON.stringify(states.at(-1)?.data)).not.toContain(unwritten);
      await first.stop();

      const releasesBefore = registry.releases.length;
      const second = await bootConsumer("resume-unwritten-b", {
        registry,
        entries: first.entries(),
      });
      expect(second.registrations.at(-1)?.topics).toContain(unwritten);
      expect([...registry.topics]).toContain(unwritten);
      expect(second.registrations.at(-1)?.topics).not.toContain(unfollowed);
      expect([...registry.topics]).not.toContain(unfollowed);
      expect(registry.releases.slice(releasesBefore).flat()).toEqual([unfollowed]);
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

  const listenerAhead = (): number => Date.now() * 1000 + 60_000_000;

  test(
    "an unsubscribe the listener refuses as superseded says so in its text, keeps the topic followed, and is sent again when called again",
    inRow(async () => {
      const topic = "notifications.team.superseded-unfollow";
      const registry = interestEntry();
      const session = await bootConsumer("superseded-unfollow", { registry });
      await session.follow(topic);
      await settle();
      registry.storedOrder = listenerAhead();
      const refused = await session.unfollow([topic]);
      await session.tick();
      const carried = session.registrations.at(-1)?.topics.includes(topic);
      const again = await session.unfollow([topic]);
      const text = refused?.content[0]?.text ?? "";

      expect({
        saysUnsubscribed: text.startsWith(`Unsubscribed: ${topic}`),
        namesTheRefusal: text.includes("refused") && text.includes(topic),
        refused: refused?.details,
        carried,
        again: again?.details,
        releases: registry.releases,
        registered: registry.topics.has(topic),
      }).toEqual({
        saysUnsubscribed: false,
        namesTheRefusal: true,
        refused: expect.objectContaining({ removed: [], refused: [topic] }),
        carried: true,
        again: { removed: [topic] },
        releases: [[topic], [topic]],
        registered: false,
      });
    })
  );

  test(
    "a resume after an unsubscribe the listener refused as superseded releases nothing and carries the topic, and a later unsubscribe sends it",
    inRow(async () => {
      const topic = "notifications.team.superseded-resume";
      const registry = interestEntry();
      const first = await bootConsumer("superseded-resume-a", { registry });
      await first.follow(topic);
      await settle();
      registry.storedOrder = listenerAhead();
      await first.unfollow([topic]);
      await first.stop();

      const releasesBefore = registry.releases.length;
      const second = await bootConsumer("superseded-resume-b", {
        registry,
        entries: first.entries(),
      });
      const atResume = registry.releases.slice(releasesBefore);
      const carried = second.registrations.at(-1)?.topics.includes(topic);
      const again = await second.unfollow([topic]);

      expect({
        atResume,
        carried,
        again: again?.details,
        registered: registry.topics.has(topic),
      }).toEqual({
        atResume: [],
        carried: true,
        again: { removed: [topic] },
        registered: false,
      });
    })
  );

  test(
    "a resume whose release of a topic the person unfollowed the listener refuses as superseded follows the topic, and the next resume releases nothing",
    inRow(async () => {
      const topic = "notifications.team.superseded-release";
      const registry = interestEntry();
      const first = await bootConsumer("superseded-release-a", { registry });
      await first.follow(topic);
      await settle();
      await unfollowRefused(first, registry, [topic]);
      await first.stop();

      registry.storedOrder = listenerAhead();
      const second = await bootConsumer("superseded-release-b", {
        registry,
        entries: first.entries(),
      });
      const carried = second.registrations.at(-1)?.topics.includes(topic);
      await second.stop();
      const releasesBefore = registry.releases.length;
      const third = await bootConsumer("superseded-release-c", {
        registry,
        entries: second.entries(),
      });

      expect({
        carried,
        atNextResume: registry.releases.slice(releasesBefore),
        carriedAgain: third.registrations.at(-1)?.topics.includes(topic),
      }).toEqual({ carried: true, atNextResume: [], carriedAgain: true });
    })
  );

  test(
    "a resume whose release the listener refuses as superseded while the session file refuses its state still releases nothing at the next resume",
    inRow(async () => {
      const topic = "notifications.team.superseded-release-unwritten";
      const registry = interestEntry();
      const first = await bootConsumer("superseded-release-unwritten-a", { registry });
      await first.follow(topic);
      await settle();
      await unfollowRefused(first, registry, [topic]);
      await first.stop();

      registry.storedOrder = listenerAhead();
      const releasesBefore = registry.releases.length;
      const second = await bootConsumer("superseded-release-unwritten-b", {
        registry,
        entries: first.entries(),
        refuseEntry: (customType) =>
          customType === REPLAY_STATE_ENTRY && registry.releases.length > releasesBefore,
      });
      const atResume = registry.releases.slice(releasesBefore);
      await second.stop();
      const releasesAtStop = registry.releases.length;
      await bootConsumer("superseded-release-unwritten-c", {
        registry,
        entries: second.entries(),
      });

      expect({
        atResume,
        atNextResume: registry.releases.slice(releasesAtStop),
      }).toEqual({ atResume: [[topic]], atNextResume: [] });
    })
  );

  test(
    "a subscription removal whose release the listener refuses as superseded follows the topic again, and a resume releases nothing",
    inRow(async () => {
      const issue = "INFRA-559";
      const topic = legacyDispatchIssueSubject(issue, ">");
      const registry = interestEntry();
      const first = await bootConsumer("superseded-removal-a", { registry });
      await first.follow(topic);
      await settle();
      registry.storedOrder = listenerAhead();
      const releasesBefore = registry.releases.length;
      first.relay(1, removal(issue, topic));
      await until(
        "the removal's release",
        rowProbe(() => registry.releases.length > releasesBefore)
      );
      await settle();
      await first.tick();
      const carried = first.registrations.at(-1)?.topics.includes(topic);
      await first.stop();
      const releasesAtStop = registry.releases.length;
      const second = await bootConsumer("superseded-removal-b", {
        registry,
        entries: first.entries(),
      });

      expect({
        carried,
        atResume: registry.releases.slice(releasesAtStop),
        carriedAgain: second.registrations.at(-1)?.topics.includes(topic),
      }).toEqual({ carried: true, atResume: [], carriedAgain: true });
    })
  );

  test(
    "a subscription removal naming both spellings of one topic whose release the listener refuses as superseded follows both again, and a resume releases neither",
    inRow(async () => {
      const issue = "INFRA-560";
      const legacy = legacyDispatchIssueSubject(issue, ">");
      const qualified = `notifications.dispatch.issue.INFRA.${issue}.>`;
      const registry = interestEntry();
      const first = await bootConsumer("superseded-twin-removal-a", { registry });
      await first.follow(qualified);
      await first.follow(legacy);
      await settle();
      registry.storedOrder = listenerAhead();
      const releasesBefore = registry.releases.length;
      const named = JSON.parse(removal(issue, qualified));
      const event = JSON.parse(named.payload);
      const both = JSON.stringify({
        ...named,
        payload: JSON.stringify({
          ...event,
          payload: { ...event.payload, topics: [qualified, legacy] },
        }),
      });
      first.relay(1, both);
      await until(
        "the removal's release",
        rowProbe(() => registry.releases.length > releasesBefore)
      );
      await settle();
      await first.tick();
      const carried = first.registrations.at(-1)?.topics ?? [];
      await first.stop();
      const releasesAtStop = registry.releases.length;
      const second = await bootConsumer("superseded-twin-removal-b", {
        registry,
        entries: first.entries(),
      });
      const carriedAgain = second.registrations.at(-1)?.topics ?? [];

      expect({
        carried: [qualified, legacy].filter((topic) => carried.includes(topic)),
        atResume: registry.releases.slice(releasesAtStop),
        carriedAgain: [qualified, legacy].filter((topic) => carriedAgain.includes(topic)),
      }).toEqual({
        carried: [qualified, legacy],
        atResume: [],
        carriedAgain: [qualified, legacy],
      });
    })
  );

  test(
    "a reconnect's registration the listener refuses as superseded is reported in the log",
    inRow(async () => {
      const warned: unknown[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warned.push(entry.context);
      });
      try {
        const session = await bootConsumer("superseded-reconnect");
        session.refuse({
          status: 409,
          reason: "interest_order_superseded",
          error: "envoy: this session's interest record stores a newer interest order",
        });
        await session.reconnect();
        await settle();

        expect(
          warned.filter((context) =>
            JSON.stringify(context ?? {}).includes("interest_order_superseded")
          )
        ).toHaveLength(1);
      } finally {
        stopSink();
      }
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
          url.pathname.endsWith(`/messages/${message}`)
            ? response({
                message: {
                  id: message,
                  body: "Delivery aside refusal-startup",
                  author: { kind: "user", id: "alice" },
                  deleted_at: null,
                  deliveries: [{ session_id: SESSION, attempt: 1, delivery: "aside" }],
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
          if (!url.pathname.includes("/messages/")) return undefined;
          live = "ses_refusal_claim_elsewhere";
          return response({
            message: { body: "Can this ship?", id: "11111111-1111-4111-8111-111111111111" },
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
