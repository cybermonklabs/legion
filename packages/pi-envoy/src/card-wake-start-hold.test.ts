import { describe, expect, test } from "bun:test";

import {
  aside,
  type CardWakeHarness,
  cardWakeHarness,
  followUp,
  oneCard,
  twoCards,
  wakeMessage,
} from "../test/card-wake-host";
import {
  CardWake,
  type CardWakeContext,
  STARTUP_TURN_CAP_MS,
  STARTUP_TURN_POLL_MS,
  startupTurnCap,
  unreadCards,
} from "./card-wake";

const TWO_OLD_CAPS_MS = 60_000;

const TEST_CAP_MS = 3_000;

async function holdsFor(host: CardWakeHarness, ms: number): Promise<void> {
  for (let held = 0; held < ms; held += STARTUP_TURN_POLL_MS) {
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
  }
}

async function heldTerminal(label: string): Promise<CardWakeHarness> {
  const host = cardWakeHarness({ mode: "tui" });
  host.markUnsent();
  host.setIdle(true);
  const card = host.card(label);
  expect(card.delivery).toMatchObject(followUp);
  host.message(card.message);
  await host.fire();
  expect(host.sent).toEqual([]);
  return host;
}

async function phaseOver(host: CardWakeHarness, sent: number): Promise<void> {
  const armed = host.delays.length;
  await host.fire();
  expect(host.delays).toHaveLength(armed);
  expect(host.card("after-the-wake").delivery).toMatchObject(aside);
  expect(host.sent).toHaveLength(sent);
}

describe("the start-turn mark holds the startup wake until a fact clears it, or a sent mark's cap", () => {
  test("the start sent and taken: a start held 60 s unsent, and sent 29 s before its run begins, is still the session's first turn, and its agent_end sends the one wake", async () => {
    const host = await heldTerminal("before-the-send");
    await holdsFor(host, TWO_OLD_CAPS_MS);
    const later = host.card("still-held");
    expect(later.delivery).toMatchObject(followUp);
    host.message(later.message);

    host.markSent(host.clock());
    await holdsFor(host, STARTUP_TURN_CAP_MS - STARTUP_TURN_POLL_MS);

    host.startTurn();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(twoCards)]);
    await phaseOver(host, 1);
  });

  test("the daemon's start never delivered: the sent mark holds the wake to its cap, 30 s from the send, and no further", async () => {
    const host = cardWakeHarness();
    host.markSent(host.clock());
    host.setIdle(true);
    const card = host.card("start-never-delivered");
    expect(card.delivery).toMatchObject(followUp);
    host.message(card.message);
    await host.fire();
    expect(host.sent).toEqual([]);
    await holdsFor(host, STARTUP_TURN_CAP_MS - STARTUP_TURN_POLL_MS);

    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
    await phaseOver(host, 1);
  });

  // If this test fails because it is brittle, delete it.
  test("a test's shorter cap: the sent mark holds the wake to it, 3 s from the send, and no further, and an unsent mark holds past it", async () => {
    let clock = 1_000;
    let sentAt: number | undefined;
    const sent: unknown[] = [];
    const timers: (() => void | Promise<void>)[] = [];
    const delays: number[] = [];
    const wake = new CardWake({
      now: () => clock,
      sendMessage: (message, options) => {
        sent.push({ message, options });
      },
      startupTurn: () => ({ session: "ses_own", sentAt }),
      isOwnSession: (session) => session === "ses_own",
      startupTurnCapMs: TEST_CAP_MS,
      unreadCards: (host, cards, owed) =>
        unreadCards(host.sessionManager.getBranch?.() ?? [], cards, owed),
    });
    const context: CardWakeContext = {
      isIdle: () => true,
      mode: "rpc",
      setTimeout: (callback, delayMs) => {
        timers.push(callback);
        delays.push(delayMs);
      },
      sessionManager: { getBranch: () => [], getEntries: () => [], getSessionId: () => "ses_own" },
    };
    const polls = async (ms: number): Promise<void> => {
      for (let held = 0; held < ms; held += STARTUP_TURN_POLL_MS) {
        clock += STARTUP_TURN_POLL_MS;
        for (const timer of timers.splice(0)) await timer();
        expect(sent).toEqual([]);
        expect(delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
      }
    };
    const card = wake.deliveryFor(false, context);
    expect(card).toMatchObject(followUp);
    wake.messageEnd(
      { role: "custom", customType: "envoy-message", details: card.details },
      context
    );
    for (const timer of timers.splice(0)) await timer();
    expect(sent).toEqual([]);
    await polls(2 * TEST_CAP_MS);
    sentAt = clock;
    await polls(TEST_CAP_MS - STARTUP_TURN_POLL_MS);

    clock += STARTUP_TURN_POLL_MS;
    for (const timer of timers.splice(0)) await timer();
    expect(sent).toEqual([wakeMessage(oneCard)]);
  });

  test("the claim refused before the send: the unsent mark cleared with no host event releases the wake at the next poll", async () => {
    const host = await heldTerminal("refused-claim");
    await holdsFor(host, TWO_OLD_CAPS_MS);

    host.clearMark();
    expect(host.sent).toEqual([]);
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
    await phaseOver(host, 1);
  });

  test("the start's send failing: the sent mark cleared with no run releases the wake at the next poll, before its cap", async () => {
    const host = await heldTerminal("failed-send");
    await holdsFor(host, TWO_OLD_CAPS_MS);
    host.markSent(host.clock());
    await holdsFor(host, STARTUP_TURN_CAP_MS / 2);

    host.clearMark();
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
    await phaseOver(host, 1);
  });

  test("the operator's first turn: its agent_start clears the unsent mark, and its agent_end sends the one wake", async () => {
    const host = await heldTerminal("operator-first");
    await holdsFor(host, TWO_OLD_CAPS_MS);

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
    await phaseOver(host, 1);
  });

  test("the session's shutdown: the wake drops the cards it held and sends nothing", async () => {
    const host = await heldTerminal("shutdown");
    await holdsFor(host, TWO_OLD_CAPS_MS);

    host.wake.cancel();
    host.clearMark();
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([]);
  });
});

// If this test fails because it is brittle, delete it.
test("ENVOY_STARTUP_TURN_CAP_MS only shortens the cap, as a whole number of milliseconds from 1 to 30 000, and any other value or none leaves 30 s", () => {
  expect(STARTUP_TURN_CAP_MS).toBe(30_000);
  const warnings: string[] = [];
  const warn = (text: string): void => {
    warnings.push(text);
  };
  expect(startupTurnCap({}, warn)).toBe(STARTUP_TURN_CAP_MS);
  expect(startupTurnCap({ ENVOY_STARTUP_TURN_CAP_MS: "" }, warn)).toBe(STARTUP_TURN_CAP_MS);
  expect(startupTurnCap({ ENVOY_STARTUP_TURN_CAP_MS: "3000" }, warn)).toBe(3_000);
  expect(startupTurnCap({ ENVOY_STARTUP_TURN_CAP_MS: "1" }, warn)).toBe(1);
  expect(startupTurnCap({ ENVOY_STARTUP_TURN_CAP_MS: "30000" }, warn)).toBe(30_000);
  expect(warnings).toEqual([]);

  for (const bad of [" ", "abc", "1.5", "-5", "0", "+5", "1e3", "0x10", "30001", "60000"]) {
    const refused: string[] = [];
    expect(
      startupTurnCap({ ENVOY_STARTUP_TURN_CAP_MS: bad }, (text) => {
        refused.push(text);
      }),
      bad
    ).toBe(STARTUP_TURN_CAP_MS);
    expect(refused, bad).toEqual([
      `ENVOY_STARTUP_TURN_CAP_MS=${bad} is no whole number of milliseconds from 1 to ${STARTUP_TURN_CAP_MS} written in digits, so the wait stays ${STARTUP_TURN_CAP_MS} ms`,
    ]);
  }
});
