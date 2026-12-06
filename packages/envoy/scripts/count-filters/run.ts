/** Runs the HTTP driver on an isolated real Dispatch; the launcher owns readiness and its DB. */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { startDispatchStack } from "../../../envoy-client/test/dispatch-stack";

const work = mkdtempSync(join(tmpdir(), "count-filters-"));
try {
  const stack = await startDispatchStack({
    work,
    identity: "cookie-dev-signin",
    binary: process.env.DISPATCH_COUNT_FILTERS_BINARY,
  });
  try {
    const driver = Bun.spawn([process.execPath, join(import.meta.dir, "count-filters.ts")], {
      env: {
        ...bunCacheOff,
        PATH: process.env.PATH,
        DISPATCH_URL: stack.url,
        DISPATCH_TOKEN: stack.token,
        DATABASE_URL: stack.databaseUrl,
        DEV_SIGNIN_P: "alice",
        DEV_SIGNIN_Q: "bob",
      },
      stdout: "inherit",
      stderr: "inherit",
    });
    process.exitCode = await driver.exited;
  } finally {
    await stack.stop();
  }
} finally {
  rmSync(work, { recursive: true, force: true });
}
