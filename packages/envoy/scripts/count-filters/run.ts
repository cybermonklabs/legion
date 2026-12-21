/** Runs the HTTP driver on an isolated real Dispatch; the launcher owns readiness and its DB. */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { startDispatchStack, testDatabaseServer } from "../../../envoy-client/test/dispatch-stack";

// The stack's drop waits through @legion/test-fixtures/wait when a backend outlives it, and
// outside `bun test` such a wait ends at LEGION_PROOF_DEADLINE_MS or refuses to start. This run's
// deadline is Bazel's: bazel/sh/deadline.sh exports its end as LEGION_DEADLINE_END, in epoch
// seconds rounded down, so its TERM comes up to 1 s after that end. The wait ends a margin before
// it, in which a drop that gives up closes its client and writes the failure that names the
// backends of the wait's last look before the TERM can cut it off.
const DEADLINE_MARGIN_MS = 5_000;
const { LEGION_DEADLINE_END, LEGION_PROOF_DEADLINE_MS } = process.env;
if (!LEGION_PROOF_DEADLINE_MS && LEGION_DEADLINE_END) {
  process.env.LEGION_PROOF_DEADLINE_MS = String(
    Number(LEGION_DEADLINE_END) * 1000 - DEADLINE_MARGIN_MS
  );
}
const work = mkdtempSync(join(tmpdir(), "count-filters-"));
try {
  const stack = await startDispatchStack({
    work,
    identity: "cookie-dev-signin",
    binary: process.env.DISPATCH_COUNT_FILTERS_BINARY,
  });
  try {
    // The driver writes the private project's access rows, which no HTTP route writes, so it
    // needs the stack's database. The shared stack gives out no DSN: the stack's database is a
    // database of its own on the test server this runner was given (`ownDatabase` replaces only
    // the URL's path), so the runner reads the database's name and puts it on that server's URL.
    const databaseName = await stack.readDatabase(
      async (database) =>
        (await database<{ name: string }[]>`select current_database() as name`)[0]?.name
    );
    if (databaseName === undefined) throw new Error("the stack's database named no database");
    const databaseUrl = new URL(testDatabaseServer());
    databaseUrl.pathname = `/${databaseName}`;
    const driver = Bun.spawn([process.execPath, join(import.meta.dir, "count-filters.ts")], {
      env: {
        ...bunCacheOff,
        PATH: process.env.PATH,
        DISPATCH_URL: stack.url,
        DISPATCH_TOKEN: stack.token,
        DATABASE_URL: databaseUrl.toString(),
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
