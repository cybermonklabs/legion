import { describe, expect, test } from "bun:test";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";

import {
  aside,
  cardWakeHarness,
  contentOf,
  followUp,
  interrupted,
  oneCard,
  wakeMessage,
} from "../test/card-wake-host";
import { type CardDelivery, STARTUP_CARD_CAP_MS, unreadCards } from "./card-wake";

describe("the delivery a card gets", () => {
  test("a card that finds a turn running is an aside that starts a turn", () => {
    const host = cardWakeHarness();
    host.run();

    expect(host.card("busy").delivery).toEqual({
      ...aside,
      details: { envoyCard: expect.any(String), handOver: "run-active", wake: "fold" },
    });
  });

  test("a card that finds the host idle after the startup phase is an aside that starts a turn", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.setIdle(true);

    expect(host.card("idle").delivery).toEqual({
      ...aside,
      details: { envoyCard: expect.any(String), handOver: "idle", wake: "fold" },
    });
  });

  test("a targeted Aside is an aside whether a turn runs or not", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    const busy = host.card("busy-aside", true).delivery;
    host.setIdle(true);
    const idle = host.card("idle-aside", true).delivery;

    expect([busy, idle]).toEqual([
      { ...aside, details: { envoyCard: expect.any(String), handOver: "run-active" } },
      { ...aside, details: { envoyCard: expect.any(String), handOver: "idle" } },
    ]);
  });

  // A context without `isIdle` cannot say no turn runs; its cards are asides with `triggerTurn`
  // all the same, and a targeted Aside stays an aside.
  test("a host that reports no idle state gets an aside, and a targeted Aside an aside", () => {
    const host = cardWakeHarness({ reportsIdle: false });

    expect([host.card("card").delivery, host.card("targeted", true).delivery]).toMatchObject([
      aside,
      aside,
    ]);
  });

  // A steer joins the host's one steering queue, which the agent loop releases one message per
  // step boundary, the queue a person's typed message waits in too. Cards that arrive faster than
  // the session takes steps would wait there without end, and a card handed while the host looks
  // idle is read as idle here but checked by the host only after its own awaits, so of several
  // handed together the rest join that queue. So no card, in any state the host is in, is a steer.
  test("no card after the startup phase goes as a steer, whatever state the host is in", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    const deliveries: CardDelivery[] = [];
    host.setIdle(true);
    deliveries.push(host.card("idle-1").delivery, host.card("idle-2").delivery);
    host.setIdle(false);
    deliveries.push(host.card("setting-up").delivery);
    host.run();
    deliveries.push(host.card("running").delivery, host.card("running-targeted", true).delivery);
    const noIdleState = cardWakeHarness({ reportsIdle: false });
    deliveries.push(noIdleState.card("no-idle-state").delivery);

    for (const delivery of deliveries) {
      expect({ deliverAs: delivery.deliverAs, triggerTurn: delivery.triggerTurn }).toEqual(aside);
    }
  });

  test("every card carries an id no other card shares", () => {
    const host = cardWakeHarness();
    const ids = [host.card("one"), host.card("two")].map(
      ({ delivery }) => delivery.details.envoyCard
    );

    expect(new Set(ids).size).toBe(2);
  });
});

// What state the host was in when the card was handed over, which the card's `details` carry onto
// the record and the entry the host persists, so a later reading of the stored transcripts can say
// which state held a waiting card.
describe("the host state a card's details carry", () => {
  test("names the startup phase for a card that phase holds", () => {
    const host = cardWakeHarness();
    host.setIdle(true);

    expect(host.card("startup-state").delivery.details.handOver).toBe("startup");
  });

  test("names an idle host for a card that finds one after the startup phase", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.setIdle(true);

    expect(host.card("idle-state").delivery.details.handOver).toBe("idle");
  });

  test("names the run for a card handed over while one is going", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    host.setIdle(false);

    expect(host.card("run-active-state").delivery.details.handOver).toBe("run-active");
  });

  test("names a prompt's setup for a card on a busy host with no run", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.setIdle(false);

    expect(host.card("prompt-setup-state").delivery.details.handOver).toBe("prompt-setup");
  });

  // A context with no `isIdle` says nothing about the host, the run this module last heard of
  // included: no state of it can be read, so none is recorded.
  test("names no state on a host that reports no idle state, though a run is active", () => {
    const host = cardWakeHarness({ reportsIdle: false });
    host.run();

    expect(host.card("unknown-state").delivery.details.handOver).toBe("unknown");
  });
});

// The host can fold an aside left over when a run settles into the context with no turn (the
// module's doc says when): the record's `message_end` reaches the extension and the host persists
// it as a `custom_message` entry, and no run reads it. The wake is one message for such cards,
// decided by the branch's order, because the host does not order a fold's `message_end` against
// the extension's `agent_end`.
describe("a card the host folds into the context with no turn", () => {
  for (const order of ["before", "after"] as const) {
    test(`wakes the session once for a card folded ${order} the run's agent_end`, async () => {
      const host = cardWakeHarness();
      host.run();
      const card = host.card(`folded-${order}`);
      host.message(host.reply());
      if (order === "after") host.end();
      host.fold(card);
      if (order === "before") host.end();
      await host.fire();

      expect(host.sent).toEqual([wakeMessage(expect.stringContaining("Envoy message"))]);
    });
  }

  test("wakes the session once for three cards folded in one window", async () => {
    const host = cardWakeHarness();
    host.run();
    const cards = [host.card("one"), host.card("two"), host.card("three")];
    host.message(host.reply());
    host.end();
    host.fold(...cards);
    await host.fire();

    expect(host.sent).toHaveLength(1);
    expect(contentOf(host.sent[0])).toContain("3 Envoy messages");
  });

  test("counts only the folded card when a card a run read is handled in the same window", async () => {
    const host = cardWakeHarness();
    host.run();
    const read = host.card("read");
    const folded = host.card("folded");
    host.branch.push(read.entry);
    host.message(host.reply());
    host.end();
    host.fold(folded);
    host.wake.messageEnd(read.message, host.context);
    await host.fire();

    expect(host.sent).toHaveLength(1);
    expect(contentOf(host.sent[0])).toContain("1 Envoy message ");
  });

  test("sends no wake for a card the run read, handled after its agent_end", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("read-mid-run");
    host.branch.push(card.entry);
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    host.wake.messageEnd(card.message, host.context);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("sends no wake for a folded targeted Aside", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("targeted-aside", true);
    host.fold(card);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  // An interrupt holds nothing back: a card the host folded after the run's last reply wakes the
  // session at once, whichever abort ended the run.
  for (const [by, reply] of [
    ["a user interrupt", interrupted],
    [
      "an abort that was not the user's",
      { stopReason: "aborted", errorMessage: "Request was aborted" },
    ],
  ] as const) {
    test(`wakes the session for a card folded after ${by}`, async () => {
      const host = cardWakeHarness();
      host.run();
      const card = host.card("after-abort");
      host.message(host.reply(reply));
      host.end();
      host.fold(card);
      await host.fire();

      expect(host.sent).toEqual([wakeMessage(oneCard)]);
    });
  }

  test("sends no wake when a run starts between the fold and the check", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("run-started");
    host.fold(card);
    host.run();
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("sends no wake when the host is busy at the check", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("busy");
    host.fold(card);
    host.setIdle(false);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  // A host busy at the check with no run is setting a prompt up or settling after one. The check
  // looks again a poll later: a run that started since reads the card, and a host idle with no
  // run since (the person interrupted that prompt's setup) wakes for it.
  test("wakes for a folded card once a prompt's setup that found the host busy ends with no run", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("before-setup");
    host.message(host.reply());
    host.end();
    host.fold(card);
    host.setIdle(false);
    await host.fire();
    expect(host.sent).toEqual([]);
    const poll = host.delays.at(-1) ?? 0;
    expect(poll).toBeGreaterThan(0);

    host.setIdle(true);
    host.advance(poll);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("leaves a folded card to the run a prompt's setup that found the host busy starts", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("before-run");
    host.message(host.reply());
    host.end();
    host.fold(card);
    host.setIdle(false);
    await host.fire();

    host.run();
    host.advance(host.delays.at(-1) ?? 0);
    await host.fire();
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([]);
  });

  test("sends no wake on a host that reports no idle state", async () => {
    const host = cardWakeHarness({ reportsIdle: false });
    host.run();
    const card = host.card("no-idle");
    host.fold(card);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("sends no wake for the session's own identity-changed notice", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    host.message({
      role: "custom",
      customType: "envoy-message",
      content: "session id changed",
      display: true,
      details: LOCAL_ENVOY_NOTICE,
    });
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("sends no wake when the session goes before the check", async () => {
    const host = cardWakeHarness();
    host.run();
    const card = host.card("cancelled");
    host.fold(card);
    host.wake.cancel();
    await host.fire();

    expect(host.sent).toEqual([]);
  });
});

// Oh My Pi's RPC mode holds every command that starts a turn until its startup is over
// (`rpc-mode.ts` `waitsForStartup`, released at `startupSettled`), and starts the sends an
// extension makes during startup only once startup discovery is done, so a card that reaches an
// idle host in the startup phase starts no turn: it goes as a follow-up, and its own
// `message_end`, which the host emits only after startup released the send, arms the check that
// wakes the session for it once the host is idle.
describe("in the startup phase", () => {
  for (const targeted of [false, true]) {
    test(`sends ${targeted ? "a targeted Aside" : "a card"} that finds an RPC host idle as a follow-up that starts no turn`, () => {
      const host = cardWakeHarness();
      host.setIdle(true);

      expect(host.card("startup-follow-up", targeted).delivery).toEqual({
        ...followUp,
        details: { envoyCard: expect.any(String), handOver: "startup", wake: "startup" },
      });
    });
  }

  // These modes do not need the RPC startup drain, so their first card starts its own turn.
  for (const mode of ["print", "json", "tui", null] as const) {
    test(`sends a card that finds the host idle as an aside in ${mode ?? "a context with no"} mode`, () => {
      const host = cardWakeHarness({ mode });
      host.setIdle(true);

      expect(host.card("startup-aside").delivery).toEqual({
        ...aside,
        details: { envoyCard: expect.any(String), handOver: "idle", wake: "fold" },
      });
    });
  }

  test("starts one turn for a Dispatch card after the RPC startup drain", async () => {
    const host = cardWakeHarness({ mode: "rpc" });
    host.setIdle(true);
    const card = host.card("Dispatch: an operator commented");
    expect(card.delivery).toMatchObject(followUp);
    // A check armed while the card is unseen waits for it, re-armed for the time left.
    host.end();
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_CARD_CAP_MS);

    host.message(card.message);
    await host.fire();
    expect(host.sent).toEqual([
      wakeMessage("1 Envoy message above arrived with no turn to read it: read it and act on it."),
    ]);

    expect(host.card("after-startup").delivery).toMatchObject(aside);
  });

  test("sends one wake for several startup cards", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    const cards = [
      host.card("startup-one"),
      host.card("startup-two"),
      host.card("startup-three", true),
    ];
    for (const card of cards) host.message(card.message);
    await host.fire();

    expect(host.sent).toHaveLength(1);
    expect(contentOf(host.sent[0])).toContain("3 Envoy messages");
  });

  test("leaves startup cards a busy check finds to the run, which read them", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    const cards = [host.card("busy-read-one"), host.card("busy-read-two")];
    host.setIdle(false);
    host.run();
    for (const card of cards) host.message(card.message);
    await host.fire();
    expect(host.sent).toEqual([]);

    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([]);
    // That check found the host idle, which ended the phase.
    expect(host.card("after-busy-read").delivery).toMatchObject(aside);
  });

  test("drops a folded startup card if the host leaves before the drain check", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    host.message(host.card("startup-then-cancelled").message);
    host.wake.cancel();
    await host.fire();
    expect(host.sent).toEqual([]);
  });

  test("wakes at the run's end for startup cards a busy check kept and no run read", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    const cards = [host.card("busy-unread-one"), host.card("busy-unread-two")];
    host.setIdle(false);
    for (const card of cards) host.message(card.message);
    await host.fire();
    expect(host.sent).toEqual([]);

    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toHaveLength(1);
    expect(contentOf(host.sent[0])).toContain("2 Envoy messages");
  });

  test("stops waiting for a startup card that never reaches the context after the cap", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    // A send the host failed: no message_end ever comes for it.
    host.card("startup-never-seen");
    host.advance(20_000);
    const seen = host.card("startup-seen");
    host.message(seen.message);
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_CARD_CAP_MS - 20_000);

    host.advance(STARTUP_CARD_CAP_MS - 20_000);
    await host.fire();
    expect(host.sent).toHaveLength(1);
    expect(contentOf(host.sent[0])).toContain("1 Envoy message ");
    expect(host.card("after-cap").delivery).toMatchObject(aside);
  });
});

// A card sent while the host sets up a prompt (busy, before its run's `agent_start`: the usage
// preflight, `before_agent_start` handlers, pi-envoy's own open-asks read) is the prompt's run's to
// read, or the host starts the turn its `triggerTurn` asks for once it settles: the wake leaves it
// alone.
describe("a card sent while the host sets up a prompt", () => {
  test("gets no wake when the host folds it before a run starts", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    const card = host.card("setup");
    expect(card.delivery).toMatchObject(aside);
    host.fold(card);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("gets no wake from the run that then starts", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    const card = host.card("setup-then-run");
    host.run();
    host.fold(card);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("gets no wake when sent after the run's agent_end and before the host settles", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    host.message(host.reply());
    host.end();
    const card = host.card("after-agent-end");
    host.fold(card);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  // A switch to a new or resumed session (`agent-session.ts` `newSession` 18243-18245,
  // `switchSession` 20377-20378, at the pinned tag) and a manual or extension compaction
  // (`session-maintenance.ts` 1659-1660 at the pinned tag) disconnect the host from the agent
  // before they abort a running run, so that run's `agent_end` never reaches an extension, and
  // the abort leaves the host idle at the `session_switch` or `session_compact` after it
  // (`agent-session.ts` 18145-18171 at the pinned tag). A run the host drops with
  // neither (a switch or a compaction that fails after its abort) is over by the next prompt sent
  // from idle, whose `input` event finds the host idle. The extension tells the wake of each such
  // event (`noteIfIdle`), and a host idle there has no run, whatever the switch's reason. Each row
  // is one event, run on a host of its own.
  test("gets no wake when sent after an event that found the host idle", async () => {
    const events = [
      "a switch to a new session",
      "a switch to a resumed session",
      "a fork",
      "a manual compaction",
      "a prompt typed after a run the host dropped unseen",
    ];
    const wakes: Record<string, number> = {};
    for (const name of events) {
      const host = cardWakeHarness();
      await host.endStartup();
      host.run();
      host.event(true);
      const card = host.card("after-drop");
      host.fold(card);
      await host.fire();
      wakes[name] = host.sent.length;
    }

    expect(wakes).toEqual(Object.fromEntries(events.map((name) => [name, 0])));
  });

  // A host seen idle has no run, whichever event it gave no extension.
  test("gets no wake when sent after a card found the host idle", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    host.setIdle(true);
    host.card("idle");
    host.setIdle(false);
    const card = host.card("after-idle-card");
    host.fold(card);
    await host.fire();

    expect(host.sent).toEqual([]);
  });

  test("gets no wake when sent after a check found the host idle", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    host.fold(host.card("woken"));
    await host.fire();
    expect(host.sent).toHaveLength(1);

    host.setIdle(false);
    host.fold(host.card("after-idle-check"));
    await host.fire();

    expect(host.sent).toHaveLength(1);
  });

  // A whole-session fork neither disconnects the agent nor aborts the run (`agent-session.ts`
  // `fork`, 18390-18494 at the pinned tag), an automatic compaction runs while the host is busy
  // with the run (between its steps, or in its post-run maintenance), and a steer typed into a
  // running turn finds it busy too: each reaches the wake as one event that finds the host busy,
  // the run goes on, and its cards keep their wake.
  test("leaves a card sent in a run its wake after an event that found the host busy", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    host.event(false);
    const card = host.card("after-run-goes-on");
    host.message(host.reply());
    host.fold(card);
    host.end();
    await host.fire();

    expect(host.sent).toHaveLength(1);
  });

  // A card that lands in a run's post-run maintenance or auto-compaction (after its last step,
  // before the extension's `agent_end`) is that run's, and its fold gets the wake.
  test("leaves a card sent in a run's post-run phase its wake", async () => {
    const host = cardWakeHarness();
    await host.endStartup();
    host.run();
    host.message(host.reply());
    const card = host.card("post-run");
    host.fold(card);
    host.end();
    await host.fire();

    expect(host.sent).toHaveLength(1);
  });
});

describe("unreadCards", () => {
  const cardEntry = (id: string) => ({
    type: "custom_message",
    details: { envoyCard: id, wake: "fold" },
  });
  const assistantEntry = { type: "message", message: { role: "assistant" } };

  test("counts a card with no assistant message after it, and one the branch does not hold", () => {
    const branch = [cardEntry("read"), assistantEntry, cardEntry("folded")];

    expect(unreadCards(branch, new Set(["read", "folded", "not-persisted"]))).toBe(2);
  });

  test("leaves the set it was given as it was", () => {
    const cards = new Set(["folded"]);
    unreadCards([cardEntry("folded")], cards);

    expect([...cards]).toEqual(["folded"]);
  });
});
