import { afterEach, expect, test } from "bun:test";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { longSessionCase, SHORT_WINDOWS } from "../test/live-stop-long-session";

const longSession = longSessionCase(
  temporaryDirectories("live-stop-omp", { root: bunModuleRoot() })
);
afterEach(longSession.close);

test.skipIf(longSession.skip)(
  "in the terminal UI on a long session with compacted history shown inline, Sends are accepted within 1 s at the 90th percentile through a turn's end, and a Stop is answered within 2 s with no long block after it",
  async () => {
    expect([...(await longSession.failures(SHORT_WINDOWS)), "shown on purpose"]).toEqual([]);
  }
);
