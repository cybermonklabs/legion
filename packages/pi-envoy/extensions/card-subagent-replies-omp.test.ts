import { afterEach, test } from "bun:test";
import { cleanupRow, directReply, skip } from "../test/card-subagent-replies-omp-fixture";

afterEach(cleanupRow);

for (const scenario of ["active", "parked", "legacy listener"] as const) {
  test.skipIf(skip)(`task subagent direct reply: ${scenario}`, () => directReply(scenario));
}
