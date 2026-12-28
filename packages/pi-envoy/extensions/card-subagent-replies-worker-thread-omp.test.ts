import { afterEach } from "bun:test";
import { cleanupRow, testDirectReply } from "../test/card-subagent-replies-omp-fixture";

afterEach(cleanupRow);

for (const scenario of ["[worker-thread]", "[worker-thread] parked"] as const) {
  testDirectReply(scenario);
}
