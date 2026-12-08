/** Every selected order drives the real extension and stores; the shared table is the oracle. */
import { describe, expect, test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import {
  advanceOrderState,
  type AttemptOrder,
  formatOrderStep,
  initialOrderState,
  nextOrderSteps,
} from "@legion/pi-shared/attempt-table";
import {
  cellCover,
  formatSelectedOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { PI_ORDER_KINDS, PiOrderDriver } from "../test/attempt-orders-pi-driver";
import { useExtensionHarness } from "../test/extension-harness";

useExtensionHarness();
const directories = temporaryDirectories("pi-attempt-orders-");

describe("Oh My Pi attempt-order cell cover", () => {
  for (const kind of PI_ORDER_KINDS) {
    const generated = ordersFor("pi", kind, "not-applicable");
    const selection = cellCover(generated);
    for (const [index, order] of selection.orders.entries()) {
      test(`pi/${kind}/not-applicable order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection));
        try {
          await runOrder(order, await PiOrderDriver.start(kind, directories()));
        } catch (error) {
          throw new Error(`${formatSelectedOrder(selection, index)}\n${messageFor(error)}`, {
            cause: error,
          });
        }
      });
    }
  }
});

describe("Oh My Pi native confirmation ownership witnesses", () => {
  const accepted = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  for (const [name, labels] of [
    ["a live native write waits behind frame recovery", [...accepted, "redeliver@0.1", "write@0.1"]],
    ["startup confirmation owns the attempt before a returned frame", [...accepted, "write@0.1", "restart@0.1", "redeliver@1.1"]],
  ] as const) {
    test(name, async () => {
      const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
      let state = initialOrderState();
      const order: AttemptOrder[number][] = [];
      for (const label of labels) {
        const step = nextOrderSteps(state, variant).steps.find((next) => formatOrderStep(next) === label);
        if (step === undefined) throw new Error(`Illegal witness step ${label}`);
        order.push(step);
        state = advanceOrderState(state, step, variant);
      }
      await runOrder(order, await PiOrderDriver.start("plain", directories()));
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
        await PiOrderDriver.start(kind, directories())
      );
    });

    test(`${kind}: a settled accept answer prevents startup recovery of the withdrawal`, async () => {
      await runOrder(
        [...settledAfterStop, { event: "restart", generation: 0, occurrence: 1 }],
        await PiOrderDriver.start(kind, directories())
      );
    });

    test(`${kind}: a settled accept answer prevents recovery after the Stop window`, async () => {
      const driver = await PiOrderDriver.start(kind, directories());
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
      await PiOrderDriver.start("plain", directories())
    );
  });
});
