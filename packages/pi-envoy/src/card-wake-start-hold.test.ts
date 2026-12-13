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

// The Legion controller's start message is its session's first turn however slowly the pod
// starts: no clock ends an unsent start-turn mark's hold, only the mark going does, and the Legion
// entry clears it on a fact (`src/card-wake.ts`, "The start turn"). One row per fact, each after
// the unsent mark held for twice the 30 s an earlier version held it for from its first read, so a
// cap of that length put back on the unsent mark sends its wake ahead of the start in every row.
// The one clearing a bound makes, the daemon's registration deadline for its own controller whose
// claim never answers, ends the process and the hold with it: no card is left to wake
// (`packages/daemon/internal/supervise/table.go`, `registrationDeadline`). A sent mark keeps its
// cap, `STARTUP_TURN_CAP_MS` from the send, until the daemon retries a start it failed to deliver
// (that cap's own doc says why): the rows that send the start hold the sent mark short of its cap,
// and one holds a start the daemon never delivered to that cap and no further. One more holds it to
// the shorter cap a test sets (`CardWakeDeps.startupTurnCapMs`, ENVOY_STARTUP_TURN_CAP_MS).

/** Twice the 30 s an earlier version capped an unsent mark's hold at, from the wake's first read
 *  of it. */
const TWO_OLD_CAPS_MS = 60_000;

/** The sent mark's cap a test sets in place of `STARTUP_TURN_CAP_MS`
 *  (`CardWakeDeps.startupTurnCapMs`, ENVOY_STARTUP_TURN_CAP_MS), a tenth of it, as the skill
 *  scenarios' controller-p0 T36 sets it. */
const TEST_CAP_MS = 3_000;

/** Runs the wake's checks for `ms` of the fake clock, one poll at a time: each sends no wake, and
 *  arms the next read of the mark one poll later. */
async function holdsFor(host: CardWakeHarness, ms: number): Promise<void> {
  for (let held = 0; held < ms; held += STARTUP_TURN_POLL_MS) {
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([]);
    expect(host.delays.at(-1)).toBe(STARTUP_TURN_POLL_MS);
  }
}

/** The operator's controller in a terminal: the mark unsent from its `session_start`, and one
 *  card that found the session idle, sent as a follow-up that starts no turn, and seen. */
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

/** The phase is over once the wake went: the wake armed no further check, and an idle card is an
 *  aside that starts its own turn. */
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
    // The phase holds however long the start takes: a card now is a startup card too.
    const later = host.card("still-held");
    expect(later.delivery).toMatchObject(followUp);
    host.message(later.message);

    // `/legion-controller-start` sends the start, and its run is slow to begin: it begins a poll
    // short of the sent mark's cap.
    host.markSent(host.clock());
    await holdsFor(host, STARTUP_TURN_CAP_MS - STARTUP_TURN_POLL_MS);

    host.startTurn();
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(twoCards)]);
    await phaseOver(host, 1);
  });

  // The daemon's controller in RPC mode is marked sent right before its ready, and a start the
  // daemon fails to deliver at that ready is only logged there: no fact clears the mark, and its
  // cap is what ends the hold (`STARTUP_TURN_CAP_MS`).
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

    // The read at the cap ends the hold with no fact behind it, and sends the one wake.
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
    await phaseOver(host, 1);
  });

  // A test whose daemon stand-in never delivers the start sets a shorter cap on the sent mark
  // (`CardWakeDeps.startupTurnCapMs`): the hold ends at that cap from the send. An unsent mark has
  // no cap and never reads it. `cardWakeHarness` passes no cap, so this row builds its wake from the
  // same pieces. A wake that ignored the cap it was given would hold this card to 30 s and send
  // nothing at 3 s.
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
      sessionManager: { getBranch: () => [], getEntries: () => [] },
    };
    // The checks the wake arms over `ms` of the fake clock, run one poll apart: each holds and
    // arms the next read a poll later.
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
    // Unsent, the mark holds past the shorter cap: that branch never reads it.
    await polls(2 * TEST_CAP_MS);
    sentAt = clock;
    await polls(TEST_CAP_MS - STARTUP_TURN_POLL_MS);

    // The read at the shorter cap ends the hold with no fact behind it, and sends the one wake.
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

    // The host rejected the send, so no run starts: the Legion entry clears the mark on that.
    host.clearMark();
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([wakeMessage(oneCard)]);
    await phaseOver(host, 1);
  });

  // A start claim that never answers, or a start command that never runs, leaves the mark unsent:
  // the operator at the terminal is the one who acts, and their first turn is what clears it.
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

    // pi-envoy's `session_shutdown` cancels the wake; the Legion entry's clears the mark.
    host.wake.cancel();
    host.clearMark();
    host.advance(STARTUP_TURN_POLL_MS);
    await host.fire();
    expect(host.sent).toEqual([]);
  });
});

// The cap envoy.ts hands the wake from ENVOY_STARTUP_TURN_CAP_MS (`startupTurnCap`): a whole
// number from 1 to `STARTUP_TURN_CAP_MS` in digits is a cap; none leaves `STARTUP_TURN_CAP_MS`, and
// any other value, 0 and one above the cap among them, leaves it too with one warning.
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
