import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { newestMessage, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  BUSY,
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  isSettledOn,
  START_MESSAGE,
  START_MESSAGE_JSON,
  settledOn,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup, startController } = createControllerFixture();
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

test.skipIf(skip)(
  "the start turn runs after startup and the TUI shows it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    await session.shows(
      "the start message and the busy row on screen while the start turn's request is held",
      START_MESSAGE,
      BUSY
    );
    start.reply("Start procedure done.");
    await settledOn(session, "Start procedure done.");
    expect(session.turns.length).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator can type during the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    await session.shows("the typed text queued as a steer", "Steering", `1. ${typed}`);
    expect(session.turns.length).toBe(1);

    start.reply("Start procedure done.");
    const next = await session.nextTurn("the typed message's model request");
    const held = conversation(next.request);
    const startAt = held.indexOf(START_MESSAGE_JSON);
    expect(startAt).toBeGreaterThanOrEqual(0);
    expect(held.indexOf(typed)).toBeGreaterThan(startAt);
    expect(newestMessage(next.request.body)).toContain(typed);
    next.reply("Typed message answered.");
    await settledOn(session, "Typed message answered.");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "Esc interrupts the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    await session.nextTurn("the start turn's model request");
    await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
    // A lone ESC byte is the Esc key. Oh My Pi aborts the held request's connection itself; the
    // stand-in answers it at cleanup.
    session.terminal.write("\x1b");
    // A Messages request after the start turn's, before the probe below is typed, is a turn the
    // host started on its own after the abort: each wait until the probe fails on it at once.
    const noRequestAfterStart = (): undefined => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came before the probe, on ${newestMessage(extra.request.body)}`
        );
      }
      return undefined;
    };
    await session.until("the interrupted start turn's assistant entry", async () => {
      noRequestAfterStart();
      return (await session.messages()).find(
        ({ message }) =>
          message.role === "assistant" &&
          message.stopReason === "aborted" &&
          message.errorMessage === "Interrupted by user"
      );
    });
    await session.until("the busy row to leave the screen", () => {
      noRequestAfterStart();
      return session.terminal.screen().includes(BUSY) ? undefined : true;
    });
    // The proposition is that the interrupted session starts no further turn, and a host that
    // does nothing emits no signal to await.
    await span(
      3_000,
      "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns.length).toBe(1);

    // A turn the host starts after that window is caught by the operator's own message, typed
    // once the window has passed, as the RPC abort row's probe does: such a turn would be the
    // second Messages request, ahead of the probe's, or a third once the probe's turn has settled.
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.terminal.write(probe);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the probe in the composer", probe);
    session.terminal.write("\r");
    const next = await session.nextTurn("the probe's model request");
    expect(newestMessage(next.request.body)).toContain(probe);
    next.reply("Probe answered.");
    await session.until("the session to settle on the probe's reply", async () => {
      const extra = session.turns[2];
      if (extra !== undefined) {
        throw new Error(
          `a model request came after the probe, on ${newestMessage(extra.request.body)}`
        );
      }
      return (await isSettledOn(session, "Probe answered.")) ? true : undefined;
    });
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);
