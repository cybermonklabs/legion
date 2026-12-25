import { createHash } from "node:crypto";
import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { bootConsumer } from "../test/consumer-delivery-session";
import { rowProbe, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import type { Delivery } from "../test/stand-in-host";

useExtensionHarness();

const ROLE = "legion-infra-infra-1234-architect";
const TOPIC = `notifications.role.${ROLE}`;
const DAEMON = "legion-daemon:INFRA";
const ROLE_FORWARD = "envoy.role.forward.";
const TASK = "Review the plan.";

type Session = {
  readonly fixture: { readonly deliveries: readonly Delivery[] };
  relay(seq: number, data: string): string;
  replies(inbox: string): readonly string[];
};

function hex32(label: string): string {
  return createHash("sha256").update(label).digest("hex").slice(0, 32);
}

function takeoverKey(storedKey: string, frameSeq: number): string {
  const sum = createHash("sha256").update(`${storedKey}:frame:${frameSeq}`).digest("hex");
  return `${ROLE_FORWARD}agent.takeover.${sum.slice(0, 32)}`;
}

function taskFrame(eventID: string, dedupeKey: string, deliveryID: string, generation: number): string {
  return JSON.stringify({
    event_id: eventID,
    source: "legion-task",
    source_session: DAEMON,
    topic: TOPIC,
    dedupe_key: dedupeKey,
    payload_summary: TASK,
    payload: JSON.stringify({ task: TASK, delivery_id: deliveryID, claim: ROLE, generation }),
  });
}

function terminalReply(session: Session, inbox: string) {
  return until(
    `settlement for ${inbox}`,
    rowProbe(() => {
      const reply = session.replies(inbox).at(-1);
      return reply === "done" || reply === "nak" ? reply : undefined;
    })
  );
}

function handed(session: Session, eventID: string): number {
  return session.fixture.deliveries.filter(
    (delivery) =>
      delivery.customType === "envoy-message" &&
      (delivery.details as { readonly event_id?: string } | undefined)?.event_id === eventID
  ).length;
}

type Copy = {
  readonly label: string;
  readonly eventID: string;
  readonly key: string;
  readonly frame: string;
};

function copiesOf(deliveryID: string, name: string) {
  const stored = `legion-task:${deliveryID}`;
  const firstEvent = hex32(`${name} first`);
  const takeover: Copy = {
    label: "the listener's takeover copy of the unread card",
    eventID: firstEvent,
    key: takeoverKey(stored, 7),
    frame: taskFrame(firstEvent, takeoverKey(stored, 7), deliveryID, 2),
  };
  const newerEvent = hex32(`${name} newer`);
  const newer: Copy = {
    label: "the daemon's newer publication under the same task key",
    eventID: newerEvent,
    key: `${ROLE_FORWARD}${stored}`,
    frame: taskFrame(newerEvent, `${ROLE_FORWARD}${stored}`, deliveryID, 3),
  };
  return { takeover, newer };
}

function renewedRetry(deliveryID: string, taken: Copy, name: string): Copy {
  const eventID = hex32(`${name} retry`);
  const key = `${ROLE_FORWARD}legion-task:${deliveryID}.${taken.eventID}`;
  return {
    label: `the daemon's retry under the key renewed from ${taken.eventID}`,
    eventID,
    key,
    frame: taskFrame(eventID, key, deliveryID, 3),
  };
}

async function twoCopiesThenRetry(name: string, deliveryID: string, takeoverFirst: boolean) {
  const session = await bootConsumer(name);
  const { takeover, newer } = copiesOf(deliveryID, name);
  expect(takeover.eventID).not.toBe(newer.eventID);
  expect(takeover.key).not.toBe(newer.key);
  expect(takeover.key).toMatch(/^envoy\.role\.forward\.agent\.takeover\.[0-9a-f]{32}$/);
  const [first, second] = takeoverFirst ? [takeover, newer] : [newer, takeover];
  expect(await terminalReply(session, session.relay(1, first.frame))).toBe("done");
  if (handed(session, first.eventID) !== 1) {
    throw new Error(`setup: ${first.label} (event ${first.eventID}, key ${first.key}) reached the host ${handed(session, first.eventID)} times, want once`);
  }
  expect(await terminalReply(session, session.relay(2, second.frame))).toBe("done");
  const retry = renewedRetry(deliveryID, first, name);
  expect(await terminalReply(session, session.relay(3, retry.frame))).toBe("done");
  if (handed(session, retry.eventID) !== 1) {
    throw new Error(`control: ${retry.label} (event ${retry.eventID}, key ${retry.key}) reached the host ${handed(session, retry.eventID)} times, want once`);
  }
  const copies = handed(session, first.eventID) + handed(session, second.eventID);
  if (copies !== 1) {
    throw new Error(
      `FAIL host-two-task-copies: task ${deliveryID} reached the host ${copies} times from two copies of one publication: ` +
        `${first.label} (event ${first.eventID}, key ${first.key}) ${handed(session, first.eventID)} times, then ` +
        `${second.label} (event ${second.eventID}, key ${second.key}) ${handed(session, second.eventID)} times; want once`
    );
  }
}

test(
  "a takeover copy and the newer publication of one task reach the host once when the takeover copy comes first",
  inRow(() => twoCopiesThenRetry("task-copies-takeover-first", "TQ4KQ2Y7HNXB3MZKD6F5WLR2CA", true))
);

test(
  "a takeover copy and the newer publication of one task reach the host once when the newer publication comes first",
  inRow(() => twoCopiesThenRetry("task-copies-newer-first", "VM7RXJ3PZQ2LK5DY4HWBNCT6EA", false))
);

test(
  "a retry under the key renewed from the taken card reaches the host after that card",
  inRow(async () => {
    const name = "task-copies-renewed-control";
    const deliveryID = "PX2NWQ6RJ4LZ7KMD3TYH5BVC2Q";
    const session = await bootConsumer(name);
    const eventID = hex32(`${name} first`);
    const key = `${ROLE_FORWARD}legion-task:${deliveryID}`;
    expect(await terminalReply(session, session.relay(1, taskFrame(eventID, key, deliveryID, 2)))).toBe("done");
    const retry = renewedRetry(deliveryID, { label: "the first copy", eventID, key, frame: "" }, name);
    expect(await terminalReply(session, session.relay(2, retry.frame))).toBe("done");
    expect([handed(session, eventID), handed(session, retry.eventID)]).toEqual([1, 1]);
  })
);
