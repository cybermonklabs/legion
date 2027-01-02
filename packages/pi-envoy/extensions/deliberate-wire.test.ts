import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { bootConsumer, SESSION } from "../test/consumer-delivery-session";
import { useExtensionHarness } from "../test/extension-harness";

useExtensionHarness();

const body = (message: string, classification: Readonly<Record<string, unknown>>) =>
  JSON.stringify({
    event_id: `dispatch-${message}`,
    source: "dispatch",
    source_event_id: message,
    topic: `notifications.agent.${SESSION}`,
    dedupe_key: `dispatch-${message}`,
    issued_at: 1,
    payload_summary: message,
    trace_id: `trace-${message}`,
    ...classification,
  });

async function bootProbe(query: string, extensionEntry?: string) {
  const session = await bootConsumer(query, extensionEntry === undefined ? {} : { extensionEntry });
  return async (
    sequence: number,
    message: string,
    classification: Readonly<Record<string, unknown>>,
    expected: "done" | "nak",
    controllerDeliveryEpoch?: string
  ) => {
    const inbox = session.relay(
      sequence,
      body(message, classification),
      controllerDeliveryEpoch === undefined ? {} : { controllerDeliveryEpoch }
    );
    const terminal = await until(`a final answer to ${message}`, () => {
      const replies = session.replies(inbox).filter((reply) => reply === "done" || reply === "nak");
      return replies.length > 0 ? replies : undefined;
    });
    expect(terminal).toEqual([expected]);
    if (expected === "nak") expect(session.replies(inbox)).toContain("refused:claim_release");
    expect(session.cards(message)).toHaveLength(expected === "done" ? 1 : 0);
  };
}

test("Pi takes deliberate broker mail with positive evidence and refuses conflicting or missing evidence", async () => {
  const checkFrame = await bootProbe("deliberate-wire-current");
  await checkFrame(1, "no delivery class", {}, "nak");
  await checkFrame(2, "false deliberate marker", { dispatch_deliberate: false }, "nak");
  await checkFrame(
    3,
    "deliberate and routine fields",
    { dispatch_deliberate: true, controller_delivery: "routine" },
    "nak"
  );
  await checkFrame(4, "deliberate and epoch", { dispatch_deliberate: true }, "nak", "7");
  await checkFrame(5, "retained deliberate class", { controller_delivery: "deliberate" }, "done");
  await checkFrame(6, "positive deliberate marker", { dispatch_deliberate: true }, "done");
});

const releasedEntry = process.env.LEGION_TEST_RELEASED_PI_ENVOY_ENTRY;
if (releasedEntry !== undefined) {
  test("released Pi Envoy 33.21.1 takes deliberate broker mail with the additive marker", async () => {
    const digest = createHash("sha256").update(await Bun.file(releasedEntry).bytes()).digest("hex");
    expect(digest).toBe("a10fe76e50316d1227fb69681e6c55f854dcd94b37e90f2ef0a4d58b7e5def2a");
    const checkFrame = await bootProbe("deliberate-wire-released", releasedEntry);
    await checkFrame(1, "released Pi plain frame", {}, "done");
    await checkFrame(2, "released Pi legacy field", { controller_delivery: "deliberate" }, "done");
    await checkFrame(3, "released Pi additive marker", { dispatch_deliberate: true }, "done");
  });
}

const earlierEntry = process.env.LEGION_TEST_EARLIER_PI_ENVOY_ENTRY;
if (earlierEntry !== undefined) {
  test("Pi candidate afc92dca withholds the old deliberate class and takes the additive marker", async () => {
    const checkFrame = await bootProbe("deliberate-wire-earlier", earlierEntry);
    await checkFrame(1, "candidate Pi legacy field", { controller_delivery: "deliberate" }, "nak");
    await checkFrame(2, "candidate Pi additive marker", { dispatch_deliberate: true }, "done");
  });
}
