/** Every selected order drives the real extension and stores; the shared table is the oracle. */
import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { messageFor } from "@legion/envoy-client/errors";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import {
  ATTEMPT_FRAME_BODY,
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  type AttemptOrder,
  cellCover,
  formatSelectedOrder,
  labelledOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders";
import {
  COMMAND_RECEIPT_ENTRY,
  commandReceipts,
  recordLateCommandReceipt,
} from "../src/dispatch-command-receipts";
import { PI_ORDER_KINDS, PiOrderDriver } from "../test/attempt-orders-pi-driver";
import { useExtensionHarness } from "../test/extension-harness";

useExtensionHarness();

describe("Oh My Pi attempt-order cell cover", () => {
  for (const kind of PI_ORDER_KINDS) {
    const generated = ordersFor("pi", kind, "not-applicable");
    const selection = cellCover(generated);
    for (const [index, order] of selection.orders.entries()) {
      test(`pi/${kind}/not-applicable order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection));
        try {
          await runOrder(order, await PiOrderDriver.start(kind));
        } catch (error) {
          throw new Error(`${formatSelectedOrder(selection, index)}\n${messageFor(error)}`, {
            cause: error,
          });
        }
      });
    }
  }
});

test("a tagged write whose save death interrupts is restored before a Stop and confirmed at startup", async () => {
  const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
  const order = labelledOrder(variant, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "unsaved-write@0.1",
    "stop@1.1",
    "stop-answer@1.1",
  ]);
  const result = await runOrder(order, await PiOrderDriver.start("plain"));
  expect(result.observed).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written", stored: "none" },
  });
});

describe("Oh My Pi native confirmation ownership witnesses", () => {
  const accepted = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  for (const [name, labels] of [
    [
      "a live native write waits behind frame recovery",
      [...accepted, "redeliver@0.1", "write@0.1"],
    ],
    [
      "startup confirmation owns the attempt before a returned frame",
      [...accepted, "write@0.1", "restart@0.1", "redeliver@1.1"],
    ],
  ] as const) {
    test(name, async () => {
      const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
      const order = labelledOrder(variant, labels);
      await runOrder(order, await PiOrderDriver.start("plain"));
    });
  }
});

describe("Oh My Pi Stop and settled-answer witnesses", () => {
  const settledAfterStop: AttemptOrder = [
    { event: "frame", generation: 0, occurrence: 1 },
    { event: "stop", generation: 0, occurrence: 1 },
    { event: "stop-answer", generation: 0, occurrence: 1 },
    {
      event: "accept",
      generation: 0,
      occurrence: 1,
      request: { generation: 0, route: "accept", ordinal: 1 },
    },
    {
      event: "answer",
      generation: 0,
      occurrence: 1,
      request: { generation: 0, route: "accept", ordinal: 1 },
    },
  ];
  for (const kind of PI_ORDER_KINDS) {
    test(`${kind}: a Stop before any restarted frame withdraws the restored reservation`, async () => {
      await runOrder(
        [
          { event: "frame", generation: 0, occurrence: 1 },
          { event: "restart", generation: 0, occurrence: 1 },
          { event: "stop", generation: 1, occurrence: 1 },
        ],
        await PiOrderDriver.start(kind)
      );
    });

    test(`${kind}: a settled accept answer prevents startup recovery of the withdrawal`, async () => {
      await runOrder(
        [...settledAfterStop, { event: "restart", generation: 0, occurrence: 1 }],
        await PiOrderDriver.start(kind)
      );
    });

    test(`${kind}: a settled accept answer prevents recovery after the Stop window`, async () => {
      const driver = await PiOrderDriver.start(kind);
      await runOrder(settledAfterStop, driver);
      expect(driver.dispatch.posts.map((post) => `${post.generation}/${post.route}`)).toEqual([
        "0/accept",
        "0/stop-answer",
      ]);
    });
  }

  test("a Stop before any restarted frame withdraws an accepted plain Send", async () => {
    await runOrder(
      [
        { event: "frame", generation: 0, occurrence: 1 },
        {
          event: "accept",
          generation: 0,
          occurrence: 1,
          request: { generation: 0, route: "accept", ordinal: 1 },
        },
        {
          event: "answer",
          generation: 0,
          occurrence: 1,
          request: { generation: 0, route: "accept", ordinal: 1 },
        },
        { event: "restart", generation: 0, occurrence: 1 },
        { event: "stop", generation: 1, occurrence: 1 },
      ],
      await PiOrderDriver.start("plain")
    );
  });
});

describe("Oh My Pi retry ownership witnesses", () => {
  const accepted = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  for (const { kind, name, labels } of [
    {
      kind: "plain",
      name: "a refused retry's card is written before the broker acknowledges its frame",
      labels: [...accepted, "retry@0.1"],
    },
    {
      kind: "plain",
      name: "a retry's unwritten card returns after a death during the accepted Send's write",
      labels: [
        "frame@0.1",
        "accept(0/accept/1)",
        "retry@0.1",
        "answer(0/accept/1)",
        "unsaved-write@0.1",
        "reply(1/written/1)",
        "reply-answer(1/written/1)",
      ],
    },
    {
      kind: "command",
      name: "a retry waits while the accepted command's frame awaits its session-file flush",
      labels: [...accepted, "retry@0.1"],
    },
    {
      kind: "command",
      name: "a returned command frame releases the relay while its saved refusal awaits Dispatch",
      labels: [
        ...accepted,
        "restart@0.1",
        "redeliver@1.1",
        "pass@1.1",
        "stop@1.1",
        "command-start@1.1",
        "stop-answer@1.1",
        "retry@1.1",
        "reply(1/reply/1)",
        "reply-answer(1/reply/1)",
        "pass@1.2",
      ],
    },
    {
      kind: "plain",
      name: "a refused older attempt's owed withdrawal is recovered when the written retry restarts",
      labels: [
        "frame@0.1",
        "stop@0.1",
        "stop-answer@0.1",
        "retry@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "unsaved-write@0.1",
      ],
    },
    {
      kind: "plain",
      name: "a Stop leaves a retry whose frame still waits in the consumer queue alone",
      labels: [
        "frame@0.1",
        "retry@0.1",
        "stop@0.1",
        "stop-answer@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
      ],
    },
  ] as const) {
    test(name, async () => {
      const order = labelledOrder({ host: "pi", kind, mode: "not-applicable" }, labels);
      await runOrder(order, await PiOrderDriver.start(kind));
    });
  }
});

// Each control below lets its run settle on the row's own await before `expect` reads it. Bun's
// `expect` waits for a pending promise in an event loop of its own, which, while a timer is armed
// (the driver's fake clock holds the host's), sleeps between the run's turns (`turnsUntil`):
// measured on Bun 1.4.4, up to a second a turn, seconds a row.
test("the oracle rejects a corrupt saved command result after restart", async () => {
  const driver = await PiOrderDriver.start("command");
  const restart = driver.restart.bind(driver);
  driver.restart = async () => {
    const file = join(driver.directory, "transcript.json");
    const entries: unknown[] = JSON.parse(readFileSync(file, "utf8"));
    const saved = commandReceipts(entries, ATTEMPT_SESSION_ID).get(
      handledAttemptKey(ATTEMPT_MESSAGE_ID, 1)
    );
    if (saved?.state !== "reply-pending") throw new Error("No saved command result to corrupt");
    const corrupt = { ...saved, body: "a corrupt saved command result" };
    entries.push({ type: "custom", customType: COMMAND_RECEIPT_ENTRY, data: corrupt });
    writeFileSync(file, JSON.stringify(entries));
    recordLateCommandReceipt(process.env, corrupt);
    await restart();
  };
  const variant = { host: "pi", kind: "command", mode: "not-applicable" } as const;
  const order = labelledOrder(variant, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "command-start@0.1",
    "command-result@0.1",
    "restart@0.1",
    "reply(1/reply/1)",
  ]);
  const run = runOrder(order, driver);
  await Promise.allSettled([run]);
  await expect(run).rejects.toThrow("commandResult");
});

for (const kind of PI_ORDER_KINDS) {
  test(`the oracle rejects a forwarded stale Pi ${kind} body`, async () => {
    const driver = await PiOrderDriver.start(kind);
    driver.dispatch.acceptedBody = ATTEMPT_FRAME_BODY[kind];
    const run = runOrder([{ event: "frame", generation: 0, occurrence: 1 }], driver);
    await Promise.allSettled([run]);
    await expect(run).rejects.toThrow("native host input");
  });
}
