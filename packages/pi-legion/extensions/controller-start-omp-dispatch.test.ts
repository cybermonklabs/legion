import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  createDispatchFixture,
  useControllerDispatchServer,
} from "../test/controller-start-omp-dispatch-support";
import {
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  waitIdle,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup } = createControllerFixture();
const { startDispatchController } = createDispatchFixture({
  cleanup,
  person: "alice",
  server: () => dispatchServer(),
});
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
}, COLD_PANE_GUARD_MS);
const directories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

test.skipIf(skip || !dispatchStackEnabled)(
  "a daemon-launched controller takes a Dispatch request as its first turn and receives peer cards",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const words = `REQUEST-${randomUUID().slice(0, 8)}: please look at the board.`;
    const { session, controller, listener } = await startDispatchController(directories, {
      beforeReady: async ({ session, live, controller, listener }) => {
        listener.hold(controller);
        await live.asPerson("POST", `/api/v1/agents/${controller}/messages`, {
          body: words,
          delivery: "steer",
        });
        await session.until(
          "Dispatch to store the addressed request",
          () => listener.held(controller)[0]
        );
        expect(session.turns).toHaveLength(0);
      },
    });
    const frame = await session.until(
      "the first request's stored delivery",
      () => listener.held(controller)[0]
    );
    const delivering = listener.deliverUntilSettled(controller, frame, { deliveries: 1 });
    const first = await session.nextTurn("the addressed request's first model turn");
    expect(conversation(first.request).split(words)).toHaveLength(2);
    first.reply("Read the request.");
    await session.until("the first request's delivery to settle", () =>
      delivering.settled ? delivering.answers : undefined
    );
    expect(delivering.answers).toEqual(["done"]);
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);
    const peer = "ses-peer-agent";
    for (const topic of [
      "notifications.role.legion-other-reviewer",
      `notifications.agent.${controller}`,
    ]) {
      const card = `PEER-CARD-${randomUUID().slice(0, 8)}`;
      const event = randomUUID();
      expect(
        await listener.relay(controller, {
          event_id: event,
          source: "agent",
          source_session: peer,
          source_event_id: `agent.${peer}.${event}`,
          topic,
          dedupe_key: `agent.${controller}.${event}`,
          issued_at: Date.now(),
          payload_summary: card,
          payload: "",
          trace_id: randomUUID(),
        })
      ).toBe("received");
      const turn = await session.nextTurn("the peer card's model request");
      expect(conversation(turn.request)).toContain(card);
      turn.reply("Read the peer's message.");
      await waitIdle(session);
    }
    expect(session.turns).toHaveLength(3);
  }
);
