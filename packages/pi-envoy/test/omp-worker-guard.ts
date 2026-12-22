import { setDefaultTimeout } from "bun:test";
import { declareGuard, isParallelWorker } from "@legion/test-fixtures/deadline";
import { COMMAND_GUARD_MS } from "./command-guard";

// Bun 1.4.4 starts --parallel workers with its default timeout rather than the
// parent's --timeout. Match the native timeout and the fixture waits there.
if (isParallelWorker()) {
  setDefaultTimeout(COMMAND_GUARD_MS);
  declareGuard(COMMAND_GUARD_MS);
}
