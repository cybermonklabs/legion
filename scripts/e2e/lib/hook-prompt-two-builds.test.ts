import { describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

const script = join(import.meta.dir, "..", "hook-prompt-two-builds.sh");
const subtest = "TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce";
const fn = scriptFunctions(script);
const runSubtest = fn("run_subtest");
const isLoopbackNatsURL = fn("is_loopback_nats_url");

function read(output: string, status: number): string {
  const work = mkdtempSync(join(tmpdir(), "hook-prompt-two-builds-"));
  try {
    mkdirSync(join(work, "tree", "packages", "daemon"), { recursive: true });
    mkdirSync(join(work, "bin"));
    const go = join(work, "bin", "go");
    writeFileSync(
      go,
      `#!/usr/bin/env bash\ncat ${JSON.stringify(join(work, "output"))}\nexit ${status}\n`
    );
    chmodSync(go, 0o755);
    writeFileSync(join(work, "output"), output);
    const run = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -uo pipefail\nsubtest=${subtest}\n${runSubtest}\nrun_subtest "$1" "$1" "$2"`,
        "bash",
        join(work, "tree"),
        join(work, "log"),
      ],
      { env: { ...process.env, PATH: `${join(work, "bin")}:${process.env.PATH}` } }
    );
    expect(run.stderr.toString()).toBe("");
    return run.stdout.toString().trim();
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
}

describe("run_subtest", () => {
  test.each([
    [
      "a PASS line beside a failing exit",
      `    --- PASS: TestIdleReleaseAndWake/${subtest} (1s)\n--- FAIL: TestIdleReleaseAndWake (2s)\nFAIL\n`,
      1,
      "UNKNOWN",
    ],
    ["a skipped parent test", "--- SKIP: TestIdleReleaseAndWake (0s)\nPASS\nok\n", 0, "SKIP"],
    [
      "a skipped subtest",
      `    --- SKIP: TestIdleReleaseAndWake/${subtest} (0s)\nPASS\nok\n`,
      0,
      "SKIP",
    ],
    ["a run that printed no line of the subtest", "ok\n", 0, "UNKNOWN"],
    [
      "a build failure",
      "# daemon/internal/daemon\nFAIL daemon/internal/daemon [build failed]\n",
      1,
      "UNKNOWN",
    ],
    [
      "a logged failure rather than the subtest's verdict",
      `    test.go:81: --- FAIL: TestIdleReleaseAndWake/${subtest} (1s)\n--- FAIL: TestIdleReleaseAndWake (2s)\nFAIL\n`,
      1,
      "UNKNOWN",
    ],
    ["control: a pass", `    --- PASS: TestIdleReleaseAndWake/${subtest} (1s)\nok\n`, 0, "PASS"],
    [
      "control: a failure",
      `    --- FAIL: TestIdleReleaseAndWake/${subtest} (1s)\nFAIL\n`,
      1,
      "FAIL",
    ],
  ] as const)("reads %s", (_, output, status, want) => {
    expect(read(output, status)).toBe(want);
  });
});

describe("is_loopback_nats_url", () => {
  test.each([
    ["nats", "nats://127.0.0.1:4222", 0],
    ["http", "http://[::1]:8222", 0],
    ["nats", "nats://test:password@127.0.0.1:4222", 1],
    ["nats", "nats://127.0.0.1:4222,nats://example.com:4222", 1],
    ["nats", "nats://example.com:4222", 1],
    ["http", "http://127.0.0.1:8222/connz", 1],
    ["http", "http://127.0.0.1:8222?server=other", 1],
    ["http", "http://127.0.0.1:65536", 1],
    ["http", "nats://127.0.0.1:4222", 1],
  ] as const)("checks %s URL %s", (scheme, url, status) => {
    const check = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -u\n${isLoopbackNatsURL}\nis_loopback_nats_url TEST_URL "$1"`,
        "bash",
        scheme,
      ],
      { env: { ...process.env, TEST_URL: url } }
    );
    expect(check.stderr.toString()).toBe("");
    expect(check.exitCode).toBe(status);
  });
});
