import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { newestMessage, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled, span } from "@legion/test-fixtures/wait";
import {
  BUSY,
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  isSettledOn,
  START_COMMAND,
  settledOn,
  submit,
  ToolListSchema,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup, startController } = createControllerFixture();
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

test.skipIf(skip)(
  "the terminal controller claims without a turn and the operator starts the first turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let registered = 0;
    const capabilities: unknown[] = [];
    const claimed = Promise.withResolvers<void>();
    const session = await startController({
      onRoleClaim: () => claimed.resolve(),
      listener: (url, body) => {
        if (url.pathname === "/v1/interests/subscribe") capabilities.push(body.capabilities);
        if (url.pathname === "/v1/roles/set") registered += 1;
        return undefined;
      },
    });
    await settled("the terminal controller's role claim", claimed.promise);
    expect(registered).toBe(1);
    expect(capabilities[0]).toContain("no-secret-request-wake");
    expect(capabilities[0]).toContain("aside");
    await submit(session, START_COMMAND);
    await session.shows(
      "the repeated command's no-op notice",
      "the controller claim already succeeded"
    );
    expect(registered).toBe(1);
    expect(session.turns).toHaveLength(0);

    const typed = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, typed);
    const first = await session.nextTurn("the operator's first model request");
    expect(newestMessage(first.request.body)).toContain(typed);
    expect(ToolListSchema.parse(first.request.body).tools.map(({ name }) => name)).toContain("ask");
    await session.shows("the operator's input while the request is held", typed, BUSY);
    first.reply("First input answered.");
    await settledOn(session, "First input answered.");

    await session.transcriptWhole();
    expect((await session.transcriptLines()).some((line) => line.includes(START_COMMAND))).toBe(
      false
    );
    const users = (await session.messages()).filter(({ message }) => message.role === "user");
    expect(users).toHaveLength(1);
    expect(JSON.stringify(users[0])).toContain(typed);
    expect(conversation(first.request)).not.toContain(START_COMMAND);
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator can steer a turn started by their first input",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController({ waitForInputReady: true });
    const input = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, input);
    const first = await session.nextTurn("the first input's model request");
    expect(newestMessage(first.request.body)).toContain(input);
    await session.shows("the busy row while the first request is held", input, BUSY);
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    await session.shows("the typed text queued as a steer", "Steering", `1. ${typed}`);
    expect(session.turns.length).toBe(1);

    first.reply("First input answered.");
    const next = await session.nextTurn("the typed message's model request");
    const held = conversation(next.request);
    const firstAt = held.indexOf(input);
    expect(firstAt).toBeGreaterThanOrEqual(0);
    expect(held.indexOf(typed)).toBeGreaterThan(firstAt);
    expect(newestMessage(next.request.body)).toContain(typed);
    next.reply("Typed message answered.");
    await settledOn(session, "Typed message answered.");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "Esc interrupts the operator's first turn without starting another",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const claimed = Promise.withResolvers<void>();
    const session = await startController({ onRoleClaim: () => claimed.resolve() });
    await settled("the terminal controller's role claim", claimed.promise);
    const input = `FIRST-${randomUUID().slice(0, 8)}`;
    await submit(session, input);
    const first = await session.nextTurn("the first input's model request");
    expect(newestMessage(first.request.body)).toContain(input);
    await session.shows("the busy row while the first request is held", input, BUSY);
    session.terminal.write("\x1b");
    const noRequestAfterAbort = (): void => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came before the probe, on ${newestMessage(extra.request.body)}`
        );
      }
    };
    await session.until("the interrupted turn's assistant entry", async () => {
      noRequestAfterAbort();
      return (await session.messages()).find(
        ({ message }) =>
          message.role === "assistant" &&
          message.stopReason === "aborted" &&
          message.errorMessage === "Interrupted by user"
      );
    });
    await session.until("the busy row to leave the screen", () => {
      noRequestAfterAbort();
      return session.terminal.screen().includes(BUSY) ? undefined : true;
    });
    await span(
      3_000,
      "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns.length).toBe(1);

    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.terminal.write(probe);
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
