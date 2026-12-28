import { afterEach } from "bun:test";
import { cleanupRow, testDirectReply } from "../test/card-subagent-replies-omp-fixture";

afterEach(cleanupRow);

for (const scenario of ["active", "parked", "legacy listener"] as const) {
  testDirectReply(scenario);
}
