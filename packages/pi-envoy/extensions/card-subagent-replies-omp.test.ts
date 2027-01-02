import { afterEach, test } from "bun:test";
import {
  cleanupRow,
  directReply,
  noticesToSubagent,
  skip,
} from "../test/card-subagent-replies-omp-fixture";

afterEach(cleanupRow);

for (const scenario of ["active", "parked", "legacy listener"] as const) {
  test.skipIf(skip)(`task subagent direct reply: ${scenario}`, () => directReply(scenario));
}

test.skipIf(skip)(
  "a notice starts no turn in an idle task subagent, and its next turn reads it",
  noticesToSubagent
);
