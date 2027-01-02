import { describe, expect, test } from "bun:test";
import type { NoDisplayOutcome } from "@legion/envoy-client/host/records";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";

import {
  aside,
  type CardWakeHarness,
  cardWakeHarness,
  contentOf,
  followUp,
  interrupted,
  oneCard,
  twoCards,
  wakeMessage,
} from "../test/card-wake-host";
import { recordEntry } from "../test/stored-records";
import {
  STARTUP_CARD_CAP_MS,
  STARTUP_TURN_CAP_MS,
  STARTUP_TURN_POLL_MS,
  unreadCards,
} from "./card-wake";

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

  test("a host that reports no idle state gets an aside, and a targeted Aside an aside", () => {
    const host = cardWakeHarness({ reportsIdle: false });

    expect([host.card("card").delivery, host.card("targeted", true).delivery]).toMatchObject([
      aside,
      aside,
    ]);
  });

  test("every card carries an id no other card shares", () => {
    const host = cardWakeHarness();
    const ids = [host.card("one"), host.card("two")].map(
      ({ delivery }) => delivery.details.envoyCard
    );

    expect(new Set(ids).size).toBe(2);
  });
});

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

  test("names no state on a host that reports no idle state, though a run is active", () => {
    const host = cardWakeHarness({ reportsIdle: false });
    host.run();

    expect(host.card("unknown-state").delivery.details.handOver).toBe("unknown");
  });
});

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

  for (const mode of ["tui", null] as const) {
    test(`sends a card that finds the host idle as an aside in ${mode ?? "a context with no"} mode`, () => {
      const host = cardWakeHarness({ mode });
      host.setIdle(true);

      expect(host.card("startup-aside").delivery).toEqual({
        ...aside,
        details: { envoyCard: expect.any(String), handOver: "idle", wake: "fold" },
      });
    });
  }

  // If this test fails because it is brittle, delete it.
  test("wakes once after the card's message_end with the host idle, and ends the phase", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    const card = host.card("startup-wake");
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
    expect(host.card("after-busy-read").delivery).toMatchObject(aside);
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

  // If this test fails because it is brittle, delete it.
  test("stops waiting for a startup card that never reaches the context after the cap", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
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

describe("while the start-turn mark names the session", () => {
  // If this test fails because it is brittle, delete it.
  test("sends a terminal's idle card as a follow-up that starts no turn while the start is unsent, and wakes for none while the mark holds, reading the mark again at each poll", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    const card = host.card("terminal-startup");
    expect(card.delivery).toEqual({
      ...followUp,
      details: { envoyCard: expect.any(String), handOver: "startup", wake: "startup" },
    });

    host.message(card.message);
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
    expect(host.card("terminal-startup-two").delivery).toMatchObject(followUp);
  });

  test("wakes at the next poll once a refused claim clears the unsent mark, with no host event", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("refused-start").message);
    await host.fire();
    expect(host.sent).toEqual([]);

    host.clearMark();
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
    expect(host.delays).toEqual([0, STARTUP_TURN_POLL_MS]);
  });

  // If this test fails because it is brittle, delete it.
  test("wakes once after the start turn's agent_end for every startup card, though the start turn's reply follows them", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    const cards = [host.card("owed-one"), host.card("owed-two", true)];
    for (const card of cards) host.message(card.message);
    await host.fire();
    expect(host.sent).toEqual([]);

    host.markSent(host.clock());
    host.startTurn();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(twoCards)]);
    expect(host.card("after-start-turn").delivery).toMatchObject(aside);
  });

  test("still owes the wake to a startup card when only the start turn's replies follow it, its tool calls included", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("owed-tool-steps").message);
    await host.fire();

    host.markSent(host.clock());
    host.setIdle(false);
    host.run();
    host.clearMark();
    host.message({ role: "user", content: "start" });
    host.message(host.reply({ stopReason: "toolUse" }));
    host.message({ role: "toolResult", content: "ok" });
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("sends no wake for a startup card that a reply after the start turn's end read, in the start turn's run", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("owed-read-in-run").message);
    await host.fire();

    host.markSent(host.clock());
    host.setIdle(false);
    host.run();
    host.clearMark();
    host.message({ role: "user", content: "start" });
    host.message(host.reply());
    const during = host.card("during-start");
    expect(during.delivery).toMatchObject(aside);
    host.message(during.message);
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([]);
  });

  test("sends no wake for a startup card that a later run read", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("owed-read-later").message);
    await host.fire();

    host.markSent(host.clock());
    host.startTurn();
    host.setIdle(false);
    host.run();
    await host.fire();
    expect(host.sent).toEqual([]);

    host.message({ role: "user", content: "typed" });
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([]);
  });

  test("sends no wake until a run's agent_start clears the unsent mark, then wakes at that run's agent_end", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("unsent-then-run").message);
    await host.fire();
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([]);

    host.setIdle(false);
    host.run();
    host.clearMark();
    await host.fire();
    expect(host.sent).toEqual([]);
    host.message({ role: "user", content: "typed first" });
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("owes the wake to a startup card seen while the mark held, when the start turn starts before any check", async () => {
    const host = cardWakeHarness();
    host.markSent(host.clock());
    host.setIdle(true);
    host.message(host.card("rpc-owed").message);
    host.setIdle(false);
    host.run();
    host.clearMark();
    await host.fire();
    expect(host.sent).toEqual([]);

    host.message({ role: "user", content: "start" });
    host.message(host.reply());
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  // If this test fails because it is brittle, delete it.
  test("holds the wake until the cap once the start was sent, then wakes: a start the host failed", async () => {
    const host = cardWakeHarness();
    host.markSent(host.clock() - 10_500);
    host.setIdle(true);
    host.message(host.card("sent-mark").message);
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
    for (let polls = 1; polls <= 19; polls += 1) {
      host.advance(STARTUP_TURN_POLL_MS);
      await host.fire();
      expect(host.sent).toEqual([]);
    }
    expect(host.delays.at(-1)).toBe(500);

    host.advance(500);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  // If this test fails because it is brittle, delete it.
  test("caps a start sent while the wake checked an unsent mark at the send's own time", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("sent-later").message);
    await host.fire();
    host.advance(5_000);
    host.markSent(host.clock());
    host.advance(STARTUP_TURN_CAP_MS - 5_000);
    await host.fire();
    expect(host.sent).toEqual([]);
    for (let polls = 1; polls < 5; polls += 1) {
      expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
      host.advance(STARTUP_TURN_POLL_MS);
      await host.fire();
      expect(host.sent).toEqual([]);
    }
    expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);

    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("records the startup release when the first callback runs after the cap", async () => {
    const host = cardWakeHarness({ record: true, startupTurnCapMs: 3_000 });
    host.markSent(1_000);
    host.setIdle(true);
    host.message(host.card("delayed-first-check").message);
    host.advance(4_500);
    await host.fire();

    expect(host.delays).toEqual([0]);
    expect(host.records).toEqual([
      { startupReleased: true, sentAt: 1_000, capMs: 3_000, at: 5_500 },
      { woke: 1 },
    ]);
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("records the startup release at the poll that reaches the effective cap", async () => {
    const host = cardWakeHarness({ record: true, startupTurnCapMs: 2_500 });
    host.markSent(1_000);
    host.setIdle(true);
    host.message(host.card("polled-release").message);
    await host.fire();
    host.advance(1_000);
    await host.fire();
    host.advance(1_000);
    await host.fire();
    expect(host.sent).toEqual([]);

    host.advance(500);
    await host.fire();

    expect(host.delays).toEqual([0, 1_000, 1_000, 500]);
    expect(host.records).toEqual([
      { heldFor: 1_000, at: 1_000 },
      { heldFor: 1_000, at: 2_000 },
      { heldFor: 500, at: 3_000 },
      { startupReleased: true, sentAt: 1_000, capMs: 2_500, at: 3_500 },
      { woke: 1 },
    ]);
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("records the default startup cap used by an expired sent mark", async () => {
    const host = cardWakeHarness({ record: true });
    host.markSent(1_000);
    host.setIdle(true);
    host.message(host.card("default-cap-release").message);
    host.advance(30_000);
    await host.fire();

    expect(host.records).toEqual([
      { startupReleased: true, sentAt: 1_000, capMs: 30_000, at: 31_000 },
      { woke: 1 },
    ]);
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("does not repeat the startup release for a later folded card", async () => {
    const host = cardWakeHarness({ record: true, startupTurnCapMs: 3_000 });
    host.markSent(1_000);
    host.setIdle(true);
    host.message(host.card("first-release").message);
    host.advance(3_000);
    await host.fire();
    host.message(host.card("after-release").message);
    await host.fire();

    expect(host.records).toEqual([
      { startupReleased: true, sentAt: 1_000, capMs: 3_000, at: 4_000 },
      { woke: 1 },
      { woke: 1 },
    ]);
    expect(host.sent).toEqual([wakeMessage(oneCard), wakeMessage(oneCard)]);
  });

  for (const { mark, setup, records, sent } of [
    { mark: "absent", setup: () => {}, records: [{ woke: 1 }], sent: [wakeMessage(oneCard)] },
    {
      mark: "unsent",
      setup: (host: CardWakeHarness) => host.markUnsent(),
      records: [{ heldFor: 1_000, at: 5_000 }],
      sent: [],
    },
    {
      mark: "foreign",
      setup: (host: CardWakeHarness) => host.markSent(1_000, "ses_task_subagent"),
      records: [{ woke: 1 }],
      sent: [wakeMessage(oneCard)],
    },
  ]) {
    test(`records no startup release for an ${mark} start-turn mark`, async () => {
      const host = cardWakeHarness({ record: true, startupTurnCapMs: 3_000 });
      setup(host);
      host.setIdle(true);
      host.message(host.card(`no-release-${mark}`).message);
      host.advance(4_000);
      await host.fire();

      expect(host.records).toEqual(records);
      expect(host.sent).toEqual(sent);
    });
  }

  test("releases the startup hold without recording when no recorder is configured", async () => {
    const host = cardWakeHarness({ startupTurnCapMs: 3_000 });
    host.markSent(1_000);
    host.setIdle(true);
    host.message(host.card("unrecorded-release").message);
    host.advance(4_500);
    await host.fire();

    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("ignores a mark whose start was sent the cap ago or more", async () => {
    const rpc = cardWakeHarness();
    rpc.markSent(rpc.clock() - STARTUP_TURN_CAP_MS);
    rpc.setIdle(true);
    rpc.message(rpc.card("stale-mark").message);
    await rpc.fire();
    expect(rpc.sent).toEqual([wakeMessage(oneCard)]);

    const terminal = cardWakeHarness({ mode: "tui" });
    terminal.markSent(terminal.clock() - STARTUP_TURN_CAP_MS);
    terminal.setIdle(true);
    expect(terminal.card("stale-mark-terminal").delivery).toMatchObject(aside);
  });

  test("ignores a mark that names another session, unsent or sent", async () => {
    const rpcUnsent = cardWakeHarness();
    rpcUnsent.markUnsent("ses_task_subagent");
    rpcUnsent.setIdle(true);
    rpcUnsent.message(rpcUnsent.card("other-session-unsent").message);
    await rpcUnsent.fire();
    expect(rpcUnsent.sent).toEqual([wakeMessage(oneCard)]);

    const rpcSent = cardWakeHarness();
    rpcSent.markSent(rpcSent.clock(), "ses_task_subagent");
    rpcSent.setIdle(true);
    rpcSent.message(rpcSent.card("other-session-sent").message);
    await rpcSent.fire();
    expect(rpcSent.sent).toEqual([wakeMessage(oneCard)]);

    const terminal = cardWakeHarness({ mode: "tui" });
    terminal.markUnsent("ses_task_subagent");
    terminal.setIdle(true);
    expect(terminal.card("other-session-terminal").delivery).toMatchObject(aside);
  });

  test("drops the cards it owes when the session goes", async () => {
    const host = cardWakeHarness({ mode: "tui" });
    host.markUnsent();
    host.setIdle(true);
    host.message(host.card("owed-then-cancelled").message);
    await host.fire();

    host.wake.cancel();
    host.markSent(host.clock());
    host.startTurn();
    await host.fire();
    expect(host.sent).toEqual([]);
  });

  for (const mode of ["tui", "rpc"] as const) {
    test(`wakes for an owed startup card when an interrupt ends the start turn (${mode})`, async () => {
      const host = cardWakeHarness({ mode });
      if (mode === "tui") host.markUnsent();
      else host.markSent(host.clock());
      host.setIdle(true);
      const card = host.card(`owed-${mode}`);
      expect(card.delivery).toMatchObject(followUp);
      host.message(card.message);
      await host.fire();
      expect(host.sent).toEqual([]);

      if (mode === "tui") host.markSent(host.clock());
      host.setIdle(false);
      host.run();
      host.clearMark();
      host.message({ role: "user", content: "start" });
      host.message(host.reply(interrupted));
      host.setIdle(true);
      host.end();
      await host.fire();
      expect(host.sent).toEqual([wakeMessage(oneCard)]);
    });
  }
});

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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("counts an owed card read only by an assistant message after the first one after it that ends a model turn", () => {
    const reply = (stopReason: string) => ({
      type: "message",
      message: { role: "assistant", stopReason },
    });
    const user = { type: "message", message: { role: "user" } };
    const toolResult = { type: "message", message: { role: "toolResult" } };
    const owed = new Set(["owed"]);
    const count = (...after: unknown[]) =>
      unreadCards([cardEntry("owed"), user, ...after], owed, owed);

    expect(count(reply("stop"))).toBe(1);
    expect(count(reply("toolUse"), toolResult, reply("stop"))).toBe(1);
    expect(count(reply("error"), reply("stop"))).toBe(1);
    expect(count(reply("stop"), cardEntry("later"), reply("stop"))).toBe(0);
    expect(count(reply("stop"), user, reply("toolUse"))).toBe(0);
    expect(unreadCards([cardEntry("owed"), user, reply("stop")], owed)).toBe(0);
  });
});

describe("a start on a conversation with messages from before", () => {
  const OWN = "ses_own";
  const PARENT = "ses_parent";
  const entry = (type: string, fields: object) => ({ type, id: crypto.randomUUID(), ...fields });
  const reply = (fields: object) =>
    entry("message", { message: { role: "assistant", content: [], ...fields } });
  const answer = reply({ stopReason: "stop" });
  const cutOff = reply({
    stopReason: "aborted",
    errorMessage: "Previous OMP process exited before completing the turn.",
  });
  const exit = entry("custom", { customType: "session_exit", data: { kind: "signal" } });
  const activation = entry("custom", { customType: "session_activation" });
  const quit = reply({ stopReason: "aborted", errorMessage: "Request was aborted" });
  const cleared = entry("reset_boundary", {});
  const wokeBefore = entry("custom_message", wakeMessage(oneCard).message);
  const mail = (details: object, sessionId = OWN) => {
    const envoyIdentity = { sessionId, source: "agent", eventId: "event-a" };
    return entry("custom_message", {
      customType: "envoy-message",
      details: { envoyIdentity, ...details },
    });
  };
  const card = (sessionId?: string) =>
    mail({ envoyCard: "card-a", handOver: "run-active", wake: "fold" }, sessionId);
  const identity = (attempt: number, sessionId = OWN) => ({
    sessionId,
    source: "dispatch",
    person: {
      resource: "comment" as const,
      id: "message-a",
      target: `session:${sessionId}`,
      mode: "steer" as const,
      attempt,
    },
  });
  const sent = (attempt = 1, sessionId = OWN) =>
    recordEntry(sessionId, "acceptance-attempt", {
      identity: identity(attempt, sessionId),
      acceptedAt: 1,
    });
  const line = () =>
    entry("message", { message: { role: "user", content: "words", tag: "message-a" } });
  const ended = (outcome: NoDisplayOutcome) =>
    recordEntry(OWN, "completion", { identity: identity(1), confirmation: "confirmed", outcome });
  const takenBack = ended({ kind: "withdrawn", shown: false, reason: "a Stop took it back" });
  const notKnown = ended({
    kind: "stop-not-known",
    shown: false,
    answer: {
      kind: "dispatch-answer",
      resource: "comment",
      id: "message-a",
      attempt: 1,
      confirmedAt: 1,
    },
  });
  const typedHere = entry("message", { message: { role: "user", content: "go on" } });

  const wakes: readonly [string, readonly unknown[], string | undefined][] = [
    ["a card that the program wrote as it stopped", [answer, exit, card(), cutOff], oneCard],
    ["a person's message that was typed", [answer, sent(), line(), cutOff], oneCard],
    ["two messages, with one wake", [answer, card(), sent(), line(), exit], twoCards],
    ["one whose turn an error ended", [card(), reply({ stopReason: "error" })], oneCard],
    ["one whose wake the program's stop cut off", [card(), cutOff, wokeBefore, cutOff], oneCard],
    ["one whose turn a quit cut off", [answer, card(), exit, quit, activation], oneCard],
    ["a Retry after a Stop", [answer, sent(), takenBack, sent(2), line()], oneCard],
    ["one that was answered", [card(), sent(), line(), answer, exit], undefined],
    [
      "one after which the model called a tool",
      [card(), reply({ stopReason: "toolUse" }), cutOff],
      undefined,
    ],
    ["one whose turn a person ended", [card(), reply(interrupted), exit], undefined],
    [
      "one whose turn a person ended as the program stopped",
      [card(), exit, reply(interrupted)],
      undefined,
    ],
    ["one that a /clear took out of the agent's view", [answer, card(), cleared, exit], undefined],
    ["one that came after a /clear", [answer, card(), cleared, card()], oneCard],
    ["one of a turn that a Stop ended", [exit, activation, card(), quit, exit], undefined],
    ["a card that starts no turn", [answer, mail({ handOver: "inert" }), exit], undefined],
    ["a card that a fork has from its parent", [answer, card(PARENT)], undefined],
    ["a typed message that a fork has from its parent", [sent(1, PARENT), line()], undefined],
    ["one that a Stop took back", [answer, sent(), takenBack, line()], undefined],
    ["one whose outcome a Stop called not known", [answer, sent(), line(), notKnown], undefined],
    ["a line that a person typed in Oh My Pi", [answer, typedHere, exit], undefined],
  ];
  test.each(wakes)("%s", async (_, branch, words) => {
    const host = cardWakeHarness();
    host.branch.push(...branch);
    host.setIdle(true);
    host.wake.resumed(host.context, OWN);
    await host.fire();
    await host.fire();
    expect(host.sent).toEqual(words === undefined ? [] : [wakeMessage(words)]);
  });

  test.each(["print", "json"] as const)(
    "starts no turn before the prompt of a run in %s mode, which then reads every message",
    async (mode) => {
      const host = cardWakeHarness({ mode });
      host.branch.push(answer, card());
      host.setIdle(true);
      host.wake.resumed(host.context, OWN);
      const arrived = host.card("card-a");
      expect(arrived.delivery).toEqual({
        ...followUp,
        details: { envoyCard: expect.any(String), handOver: "startup" },
      });
      host.message(arrived.message);
      host.advance(3_000);
      await host.fire();
      host.startTurn();
      await host.fire();
      expect(host.sent).toEqual([]);
      expect(host.card("card-b").delivery).toMatchObject(aside);
    }
  );

  test("a card that comes during the start counts once", async () => {
    const host = cardWakeHarness();
    host.setIdle(true);
    const { message } = host.card("card-a");
    const envoyIdentity = { sessionId: OWN, source: "agent", eventId: "event-a" };
    host.branch.push(answer);
    host.message({ ...message, details: Object.assign({ envoyIdentity }, message["details"]) });
    host.wake.resumed(host.context, OWN);
    await host.fire();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("a start that cannot read the conversation looks again until it can", async () => {
    const host = cardWakeHarness();
    host.branch.push(answer, card());
    host.setIdle(true);
    host.setUnreadable(true);
    host.wake.resumed(host.context, OWN);
    await host.fire();
    host.setUnreadable(false);
    await host.fire();
    host.setUnreadable(true);
    await host.fire();
    expect(host.sent).toEqual([]);
    host.setUnreadable(false);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("the turn that the start brings comes first, and a message that it reads gets no wake", async () => {
    const host = cardWakeHarness();
    host.branch.push(answer, card());
    host.setIdle(true);
    host.markUnsent();
    host.wake.resumed(host.context, OWN);
    await host.fire();
    expect(host.sent).toEqual([]);
    host.startTurn();
    await host.fire();
    expect(host.sent).toEqual([]);
  });

  test("a message whose start never gets its turn is woken for once Legion gives the turn up", async () => {
    const host = cardWakeHarness();
    host.branch.push(answer, card());
    host.setIdle(true);
    host.markUnsent();
    host.wake.resumed(host.context, OWN);
    await host.fire();
    host.clearMark();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });

  test("a message that the start's own turn did not get to read is woken for after it", async () => {
    const host = cardWakeHarness();
    host.branch.push(answer, card());
    host.wake.resumed(host.context, OWN);
    host.run();
    await host.fire();
    host.message(host.reply({ stopReason: "error" }));
    expect(host.sent).toEqual([]);
    host.setIdle(true);
    host.end();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
  });
});
