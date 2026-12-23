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

setDefaultTimeout(HANG_GUARD_MS);

useScratchDirectory();

afterEach(() => {
  closeServers();
});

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
