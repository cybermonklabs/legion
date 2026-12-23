import { setDefaultTimeout } from "bun:test";
import { declareGuard, isParallelWorker } from "@legion/test-fixtures/deadline";

const GUARD_MS = 300_000;
if (isParallelWorker()) {
  setDefaultTimeout(GUARD_MS);
  declareGuard(GUARD_MS);
}
