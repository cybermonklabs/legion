import { afterEach, expect, test } from "bun:test";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { legacySteps, startLegacyScenario } from "../test/controller-feeds-legacy-support";
import {
  createDispatchFixture,
  useControllerDispatchServer,
} from "../test/controller-start-omp-dispatch-support";
import { COLD_PANE_GUARD_MS, createControllerFixture } from "../test/controller-start-omp-support";

const SCENARIO_PERSON = "alice";
const { skip, setup } = ompNatsGuard();
const { cleanup } = createControllerFixture();
const dispatch = createDispatchFixture({
  cleanup,
  person: SCENARIO_PERSON,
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
const dispatchDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();
const stepDirectories = temporaryDirectory("controller-feeds-legacy");
const steps = await legacySteps();

test.skipIf(skip || !dispatchStackEnabled)(
  "TestALegacyControllerKeepsOneSessionThroughItsMessagesAndStuckCalls",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    expect(steps.map((each) => each.name)).toContain("messages reach the addressed controller");
    const { scenario, run } = await startLegacyScenario({
      fixture: { cleanup },
      dispatch,
      nats: setup().nats,
      directories: dispatchDirectories,
      person: SCENARIO_PERSON,
      steps,
      root: stepDirectories,
    });
    for (const step of steps) await run(step);
    expect(scenario.sends.filter((each) => each.step === "start")).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);
