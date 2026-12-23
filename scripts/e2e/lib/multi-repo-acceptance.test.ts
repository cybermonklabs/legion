import { afterEach, describe, expect, setDefaultTimeout, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import {
  closeServers,
  daemonBearer,
  daemonStub,
  daemonTokenFile,
  dir,
  dispatchStub,
  fullInputs,
  run,
  useScratchDirectory,
} from "./multi-repo-acceptance-harness";

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own.
setDefaultTimeout(HANG_GUARD_MS);

// The acceptance observer's failed Dispatch reads must not print the bearer.
// The stubs and fakes it runs against are in multi-repo-acceptance-harness.ts.
useScratchDirectory();

afterEach(() => {
  closeServers();
}, 200_000);

describe("a failed Dispatch read never prints the bearer", () => {
  test("done against a 404'd issue fails without the Dispatch token anywhere in stdout or stderr", async () => {
    const daemonServer = daemonStub();
    const dispatchServer = dispatchStub({});
    const env = fullInputs(
      `http://127.0.0.1:${daemonServer.port}`,
      `http://127.0.0.1:${dispatchServer.port}`
    );
    const { status, stdout, stderr } = await run(["done", "ACME-404"], env);
    expect(status).not.toBe(0);
    expect(stdout).not.toContain("dispatch-bearer");
    expect(stderr).not.toContain("dispatch-bearer");
    expect(stderr).not.toContain("Authorization");
    expect(stderr).toContain("GET");
    expect(stderr).toContain("failed");
  });
});

// Daemon API contract entry 20261130025255: the daemon answers its state only to a bearer of its
// own. The observer reads it with LEGION_E2E_DAEMON_TOKEN_FILE's bearer, which the stand-in daemon
// checks; a bearer it refuses fails the read, and neither run prints the bearer. `negative
// no-repo` reads the state first and Dispatch after: the stand-in Dispatch knows no issue, so a
// run whose state read was served stops at the Dispatch read instead.
describe("the state read presents the daemon's bearer", () => {
  test("the daemon's own bearer reads the state, and one it refuses fails the read", async () => {
    const daemonServer = daemonStub();
    const dispatchServer = dispatchStub({});
    const env = fullInputs(
      `http://127.0.0.1:${daemonServer.port}`,
      `http://127.0.0.1:${dispatchServer.port}`
    );
    const stateFailed = `GET http://127.0.0.1:${daemonServer.port}/legion/v1/state: failed`;
    const dispatchFailed = `GET http://127.0.0.1:${dispatchServer.port}/api/v1/issues/ACME-9: failed`;

    const read = await run(["negative", "no-repo", "ACME-9"], env);
    expect(read.stderr).not.toContain(stateFailed);
    expect(read.stderr).toContain(dispatchFailed);

    const wrong = join(dir, "wrong-daemon-token");
    writeFileSync(wrong, "not-the-daemon-bearer\n");
    const refused = await run(["negative", "no-repo", "ACME-9"], {
      ...env,
      LEGION_E2E_DAEMON_TOKEN_FILE: wrong,
    });
    expect(refused.status).not.toBe(0);
    expect(refused.stderr).toContain(stateFailed);
    for (const output of [read.stdout, read.stderr, refused.stdout, refused.stderr]) {
      expect(output).not.toContain(daemonBearer);
      expect(output).not.toContain("not-the-daemon-bearer");
    }
    expect(readFileSync(daemonTokenFile, "utf8")).toBe(`${daemonBearer}\n`);
  });
});
