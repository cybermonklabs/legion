import { afterEach, test } from "bun:test";
import { cleanupRow, directReply, skip } from "../test/card-subagent-replies-omp-fixture";

afterEach(cleanupRow);

for (const scenario of ["[worker-thread]", "[worker-thread] parked"] as const) {
  test.skipIf(skip)(`task subagent direct reply: ${scenario}`, () => directReply(scenario));
}
