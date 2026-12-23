import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("pod-airlock");
const script = join(import.meta.dir, "..", "pod-airlock.sh");
// Record the Bazel handoff and any attempt to start the stack or change the host.
// None of these commands can run for real in the unit tests.
const recorded = [
  "bazel",
  "curl",
  "gh",
  "git",
  "jq",
  "psql",
  "setsid",
  "sudo",
  "sysctl",
  "unshare",
  "update-ca-certificates",
];

function run(inBazel: boolean) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const tmp = join(dir, "tmp");
  const calls = join(dir, "calls.log");
  mkdirSync(bin);
  mkdirSync(tmp);
  for (const name of recorded) {
    writeFileSync(
      join(bin, name),
      `#!/bin/sh\nprintf '%s: %s\\n' "$PWD" "${name} $*" >>${JSON.stringify(calls)}\nexit 47\n`,
      { mode: 0o755 }
    );
  }
  const result = Bun.spawnSync(["bash", relative(dir, script)], {
    cwd: dir,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TMPDIR: tmp,
      ...(inBazel && {
        TEST_SRCDIR: dir,
        GITHUB_ACTIONS: "true",
        RUNNER_ENVIRONMENT: "self-hosted",
      }),
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    code: result.exitCode,
    output: result.stdout.toString() + result.stderr.toString(),
    calls: existsSync(calls) ? readFileSync(calls, "utf8").trim().split("\n") : [],
    made: readdirSync(tmp),
  };
}

test("pod-airlock.sh hands off to Bazel from the checkout outside GitHub Actions", () => {
  const result = run(false);
  const root = realpathSync(join(import.meta.dir, "..", "..", ".."));
  expect(result.code).toBe(47);
  expect(result.calls).toEqual([`${root}: bazel test //scripts:pod_airlock_test`]);
  expect(result.made).toEqual([]);
});

test("under Bazel on a self-hosted runner, pod-airlock.sh reaches the PostgreSQL prerequisite", () => {
  const result = run(true);
  expect(result.code).toBe(3);
  expect(result.calls).toEqual([]);
  expect(result.output).toContain(
    "neither DEV_BROKER_POSTGRES_URL nor LEGION_TEST_PG_DSN names a PostgreSQL server"
  );
});
