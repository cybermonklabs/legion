import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { newestMessage, ompNatsGuard, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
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

const THIS_FILE = "packages/pi-legion/extensions/controller-start-omp-terminal.test.ts";

interface StartTurn {
  readonly turnCount: number;
}

async function observeStartTurn(): Promise<StartTurn> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  await session.shows(
    "the start message and the busy row on screen while the start turn's request is held",
    START_MESSAGE,
    BUSY
  );
  start.reply("Start procedure done.");
  await settledOn(session, "Start procedure done.");
  return { turnCount: session.turns.length };
}

test.skipIf(skip)(
  "the start turn runs after startup and the TUI shows it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { turnCount } = await observeAction(
      { file: THIS_FILE, name: "the start turn runs after startup and the TUI shows it" },
      observeStartTurn
    );
    expect(turnCount).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

interface TypedDuringStart {
  readonly typed: string;
  readonly turnsWhenQueued: number;
  readonly next: Request;
}

async function observeTypedDuringStart(): Promise<TypedDuringStart> {
  const session = await startController();
  const start = await session.nextTurn("the start turn's model request");
  await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
  const typed = `TYPED-${randomUUID().slice(0, 8)}`;
  session.terminal.write(typed);
  await session.shows("the typed text in the composer", typed);
  session.terminal.write("\r");
  await session.shows("the typed text queued as a steer", "Steering", `1. ${typed}`);
  const turnsWhenQueued = session.turns.length;

  start.reply("Start procedure done.");
  const next = await session.nextTurn("the typed message's model request");
  next.reply("Typed message answered.");
  await settledOn(session, "Typed message answered.");
  return { typed, turnsWhenQueued, next: next.request };
}

test.skipIf(skip)(
  "the operator can type during the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { typed, turnsWhenQueued, next } = await observeAction(
      { file: THIS_FILE, name: "the operator can type during the start turn" },
      observeTypedDuringStart
    );
    expect(turnsWhenQueued).toBe(1);

    const held = conversation(next);
    const startAt = held.indexOf(START_MESSAGE_JSON);
    expect(startAt).toBeGreaterThanOrEqual(0);
    expect(held.indexOf(typed)).toBeGreaterThan(startAt);
    expect(newestMessage(next.body)).toContain(typed);
  },
  COLD_PANE_GUARD_MS
);

interface InterruptedStart {
  readonly turnsAfterWindow: number;
  readonly probe: string;
  readonly next: Request;
  readonly turns: number;
}

async function observeInterruptedStart(): Promise<InterruptedStart> {
  const session = await startController();
  await session.nextTurn("the start turn's model request");
  await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
  session.terminal.write("\x1b");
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
  await span(
    3_000,
    "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
  );
  const turnsAfterWindow = session.turns.length;

  const probe = `PROBE-${randomUUID().slice(0, 8)}`;
  session.terminal.write(probe);
  await session.shows("the probe in the composer", probe);
  session.terminal.write("\r");
  const next = await session.nextTurn("the probe's model request");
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
  return { turnsAfterWindow, probe, next: next.request, turns: session.turns.length };
}

test.skipIf(skip)(
  "Esc interrupts the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { turnsAfterWindow, probe, next, turns } = await observeAction(
      { file: THIS_FILE, name: "Esc interrupts the start turn" },
      observeInterruptedStart
    );
    expect(turnsAfterWindow).toBe(1);
    expect(newestMessage(next.body)).toContain(probe);
    expect(turns).toBe(2);
  },
  COLD_PANE_GUARD_MS
);
