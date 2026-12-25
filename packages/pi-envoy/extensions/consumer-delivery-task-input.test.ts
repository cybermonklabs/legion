import { expect, test } from "bun:test";
import { takeTaskInput } from "@legion/pi-shared/task-input";
import { until } from "@legion/test-fixtures/wait";
import { bootConsumer, SESSION } from "../test/consumer-delivery-session";
import { rowProbe, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";

useExtensionHarness();

const ROLE = "infra-1234-tester";
const TOPIC = `notifications.role.${ROLE}`;

function taskFrame(
  eventID: string,
  deliveryID: string,
  { source = "legion-task", dedupeKey = eventID }: { source?: string; dedupeKey?: string } = {}
): string {
  return JSON.stringify({
    event_id: eventID,
    source,
    source_session: source === "agent" ? "ses_peer" : "legion-daemon:infra",
    topic: TOPIC,
    dedupe_key:
      source === "agent"
        ? "envoy.role.forward.publish.0123456789abcdef0123456789abcdef"
        : `envoy.role.forward.legion-task:${dedupeKey}`,
    payload_summary: "Test the change.",
    payload: JSON.stringify({ claim: ROLE, delivery_id: deliveryID, task: "Test the change." }),
  });
}

function terminalReply(session: { replies(inbox: string): readonly string[] }, inbox: string) {
  return until(
    `settlement for ${inbox}`,
    rowProbe(() => {
      const reply = session.replies(inbox).at(-1);
      return reply === "done" || reply === "nak" ? reply : undefined;
    })
  );
}

async function done(session: { replies(inbox: string): readonly string[] }, inbox: string) {
  expect(await terminalReply(session, inbox)).toBe("done");
}

test(
  "an ordinary role card with a task delivery ID does not reserve that task",
  inRow(async () => {
    const session = await bootConsumer("task-input-spoof");
    const deliveryID = "task-input-spoof-delivery";
    const ordinary = session.relay(
      1,
      taskFrame("ordinary-role-card", deliveryID, { source: "agent" })
    );
    await done(session, ordinary);
    expect(session.cards("ordinary-role-card")).toHaveLength(1);
    const release = takeTaskInput(SESSION, deliveryID, "recovery");
    expect(release).toMatchObject({ first: true });
    release?.release();

    const task = session.relay(2, taskFrame("first-task-card", deliveryID));
    await done(session, task);
    expect(session.cards("first-task-card").map((card) => card.options)).toEqual([
      { deliverAs: "aside", triggerTurn: true },
    ]);
    expect(takeTaskInput(SESSION, deliveryID, "recovery")).toBeUndefined();
  })
);

test(
  "a genuine task card that arrives after recovery settles without reaching the host",
  inRow(async () => {
    const session = await bootConsumer("task-input-late");
    const control = session.relay(1, taskFrame("visible-task-card", "task-input-visible-delivery"));
    await done(session, control);
    expect(session.cards("visible-task-card").map((card) => card.options)).toEqual([
      { deliverAs: "aside", triggerTurn: true },
    ]);

    const deliveryID = "task-input-late-delivery";
    expect(takeTaskInput(SESSION, deliveryID, "recovery")).toMatchObject({ first: true });

    const late = session.relay(2, taskFrame("late-task-card", deliveryID));
    await done(session, late);
    expect(session.replies(late)).toEqual(["received", "done"]);
    expect(session.cards("late-task-card")).toHaveLength(0);
  })
);

test(
  "a synchronous host refusal lets recovery take the same task",
  inRow(async () => {
    const deliveryID = "task-input-refused-delivery";
    let refusedWhileReserved = false;
    const session = await bootConsumer("task-input-refused", {
      refuseCard: (message) => {
        if (message.details?.event_id !== "refused-task-card") return false;
        const recovery = takeTaskInput(SESSION, deliveryID, "recovery");
        refusedWhileReserved = recovery === undefined;
        recovery?.release();
        return true;
      },
    });
    const refused = session.relay(1, taskFrame("refused-task-card", deliveryID));
    expect(await terminalReply(session, refused)).toBe("nak");
    expect(refusedWhileReserved).toBe(true);
    expect(takeTaskInput(SESSION, deliveryID, "recovery")).toMatchObject({ first: true });
  })
);

test(
  "Envoy deduplicates an event or key but hands a deliberate resend of the same task to the host",
  inRow(async () => {
    const session = await bootConsumer("task-input-resend");
    const deliveryID = "task-input-resend-delivery";
    const firstEvent = "f2e3bf540fc0699116f038a69ff8d51a";
    const frame = taskFrame(firstEvent, deliveryID, { dedupeKey: deliveryID });
    await done(session, session.relay(1, frame));
    await done(session, session.relay(2, frame));
    const duplicate = taskFrame("duplicate-key-card", deliveryID, { dedupeKey: deliveryID });
    await done(session, session.relay(3, duplicate));
    const resend = taskFrame("resend-task-card", deliveryID, {
      dedupeKey: `${deliveryID}.${firstEvent}`,
    });
    await done(session, session.relay(4, resend));

    expect(session.cards("duplicate-key-card")).toHaveLength(0);
    expect(session.cards(firstEvent)).toHaveLength(1);
    expect(session.cards("resend-task-card")).toHaveLength(1);
  })
);
