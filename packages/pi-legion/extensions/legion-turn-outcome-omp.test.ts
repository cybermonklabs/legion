import { afterEach, expect, test } from "bun:test";
import {
  type Cleanup,
  type LegionPaneProgress,
  ompNatsGuard,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { STOPPED_BEFORE_REQUEST } from "../src/turn-outcome";
import { PANE_ROW_GUARD_MS } from "../test/phase-stall-pane";
import { roleCards } from "../test/role-card";

const { skip, setup } = ompNatsGuard();
const cleanup: Cleanup = [];

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

function outcomes({ requests }: Pick<LegionPaneProgress, "requests">): Record<string, unknown>[] {
  return requests
    .filter((request) => request.path === "/legion/v1/claims/turn-outcome")
    .map((request) => request.body);
}

test.skipIf(skip)(
  "a run that the cost cap stops before its first request is reported refused, not clean",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const { binary, nats } = setup();
    const card = roleCards(cleanup, nats, "legion-capped-cap-2-implementer");
    let ended = 0;
    const run = await runLegionPane(
      binary,
      [[{ type: "text", text: "Understood." }], [{ type: "text", text: "A reply past the cap." }]],
      {
        name: "capped",
        nats,
        role: "implementer",
        tree: "CAP-1",
        issue: "CAP-2",
        providers: [
          { provider: "standin", models: ["standin-model"], usdPerMillionTokens: 1_000_000 },
        ],
        config: ["session:", "  maxCost: 1"],
        prompt: [
          "Work CAP-2.",
          async (requests) => {
            ended = 1;
            await card(requests, "The tester has read the change.");
          },
        ],
        settledWhen: {
          what: "the run's outcome",
          done: (progress) => outcomes(progress).length > ended,
        },
      },
      cleanup
    );

    expect(run.turns()).toHaveLength(1);
    expect(outcomes(run)).toMatchObject([
      { sequence: 1, outcome: "clean" },
      { sequence: 2, outcome: "refused", message: STOPPED_BEFORE_REQUEST, unprompted: true },
    ]);
  },
  60_000
);
