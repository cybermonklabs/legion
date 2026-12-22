import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { z } from "zod";
import {
  createRecordsFixture,
  forwardToStack,
  RELAY_FAILURES_BEFORE_NOTICE,
  useControllerDispatchServer,
} from "../test/controller-start-omp-records-support";
import {
  answerTurnsUntil,
  answerUntilWordsReachTheModel,
  COLD_PANE_GUARD_MS,
  createControllerFixture,
  START_MESSAGE,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup } = createControllerFixture();
const { startRecordsController } = createRecordsFixture({
  cleanup,
  person: "alice",
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();
// A person writes to the controller just before its process dies, and the daemon starts a new
// session in its place. The new session's registration names the session it replaces
// (`replaces`, as the daemon names the session its controller abandoned: replacedSession in
// packages/daemon/internal/api/claims.go), so its role claim names it as `previous_session_id`.
// The listener copies the message the dead session never read to the new session's agent
// subject, its Dispatch delivery unchanged (handOverDirectFrame in
// packages/envoy/cmd/listener/role_handover.go), and names the new session as that session's
// successor (GET /v1/sessions/<session>/successors), which Dispatch reads to let the new session
// answer the delivery (lookUpRoleHolderReply in
// packages/envoy/internal/dispatch/api/role_route_reply.go). The request is the person's, so the
// new session checks the copy against the one Dispatch stored, which names the dead session as
// its recipient and the new one as its successor, settles it, and takes it as its turn.
//
// Dispatch and the person's message are the real server's, sent as a person sends it. What stands
// in is the listener (`dispatchListener`): its store of the message while no consumer reads it,
// its copy at the claim, its successor answer, and its relay's redelivery of a copy the session
// sends back. The copy lands at the claim, before the new session's start turn, and the session
// sends it back while its start turn is still to run (the startup mark, `checkControllerRequest`
// in packages/pi-envoy/extensions/envoy.ts). The listener delivers it again only after a wait of
// its own (`relayNakDelayFor`, 1 s and then doubling), which outlasts that hold; the stand-in
// delivers it again once the new session's start turn has reached the model, the moment the hold
// has ended, so the copy is taken whatever the machine's load makes of the time between the claim
// and that turn. A session that kept sending the copy back after its start turn still answers
// `nak` to every delivery the case allows, and fails the row.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's message that the listener hands from the controller's dead session to the session replacing it reaches the new session's model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const registered = z
      .record(z.string(), z.unknown())
      .parse(
        JSON.parse(
          await readFile(
            path.resolve(
              import.meta.dir,
              "../../contracts/fixtures/daemon-api/register-controller.json"
            ),
            "utf8"
          )
        )
      );
    let first: string | undefined;
    const { session, live, listener, controller, taken } = await startRecordsController(
      handoverDirectories,
      {
        register: (body) => {
          const registering = typeof body.sessionId === "string" ? body.sessionId : "";
          first ??= registering;
          return Response.json(
            registering === first ? registered : { ...registered, replaces: first }
          );
        },
      }
    );

    listener.redeliverHandoversWhen(() =>
      session.until("the new session's start turn at the model", () =>
        session.turns.length > taken ? true : undefined
      )
    );
    listener.hold(controller);
    const words = `REQUEST-HANDED-${randomUUID().slice(0, 8)}: please look at the board.`;
    await live.asPerson<{ readonly id: string }>("POST", `/api/v1/agents/${controller}/messages`, {
      body: words,
      delivery: "steer",
    });
    await session.until("Dispatch's send of the person's message to the controller", () =>
      listener.held(controller).length > 0 ? true : undefined
    );

    // The process dies, and the daemon starts a new session, then gives it its start prompt.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    if (typeof fresh !== "string" || fresh === controller) {
      throw new Error(`the restart started no new session: ${String(fresh)}`);
    }
    session.deliver(START_MESSAGE);
    const handed = await session.until("the listener's hand-over of the person's message", () =>
      listener.handovers.find((each) => each.from === controller)
    );
    expect(handed.to).toBe(fresh);
    const answered = await answerTurnsUntil(
      session,
      taken,
      "the new session to settle the copy of the person's message",
      () => (handed.copy.settled ? handed.copy.answers : undefined)
    );
    expect(answered.value.at(-1)).toBe("done");
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch answers 503 to the read of a person's stored message for the first three deliveries of
// its frame, as a Dispatch that restarts does. The controller cannot check the frame against the
// copy Dispatch stored, so it sends the frame back to the relay each time, and takes it as its turn
// once the read answers.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's request waits in the relay while Dispatch cannot answer the read of its stored copy, and reaches the model after recovery",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let unavailable = true;
    let threadPath: string | undefined;
    let refusedCalls = 0;
    const { session, live, listener, controller, taken } = await startRecordsController(
      outageDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (unavailable && request.method === "GET" && url.pathname === threadPath) {
                refusedCalls += 1;
                return Response.json(
                  { code: "UNAVAILABLE", message: "Dispatch restarting" },
                  { status: 503 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    listener.hold(controller);
    const words = "Please read the issue board after Dispatch comes back.";
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "steer" }
    );
    threadPath = `/api/v1/messages/${sent.id}`;
    const frame = await session.until(
      "Dispatch's stored delivery",
      () => listener.held(controller)[0]
    );
    const delivery = listener.deliverUntilSettled(controller, frame, {
      deliveries: RELAY_FAILURES_BEFORE_NOTICE + 1,
      before: (attempt) => {
        unavailable = attempt <= RELAY_FAILURES_BEFORE_NOTICE;
      },
    });
    const answered = await answerTurnsUntil(session, taken, "the request delivery to settle", () =>
      delivery.settled ? delivery.answers : undefined
    );
    expect(refusedCalls).toBeGreaterThanOrEqual(RELAY_FAILURES_BEFORE_NOTICE);
    expect(answered.value).toEqual(["nak", "nak", "nak", "done"]);
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);
