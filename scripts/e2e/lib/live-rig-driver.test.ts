import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const scratch = temporaryDirectories("live-rig-driver");
const host = hostGate({ programs: ["bash", "go", "cc"] });
const prepare = scriptFunctions(join(import.meta.dir, "live-rig.sh"))("live_rig_prepare_driver");
const subtestPattern = scriptFunctions(join(import.meta.dir, "live-rig.sh"))(
  "live_rig_subtest_pattern"
);

// subtestPatternOf runs live_rig_subtest_pattern for a script whose test has the subtests one and
// two, with args as the script's arguments.
const subtestPatternOf = (...args: string[]) =>
  Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail\n${subtestPattern}\nlive_rig_subtest_pattern proof.sh '^TestProof$' one two -- "$@"`,
      "bash",
      ...args,
    ],
    {
      env: { PATH: process.env.PATH ?? "" },
      stdout: "pipe",
      stderr: "pipe",
    }
  );

test("an entry script's pattern is its test, or the one subtest its argument names", () => {
  for (const [args, pattern] of [
    [[], "^TestProof$"],
    [["one"], "^TestProof$/^one$"],
    [["two"], "^TestProof$/^two$"],
  ] as const) {
    const run = subtestPatternOf(...args);
    expect(run.exitCode, run.stderr.toString()).toBe(0);
    expect(run.stdout.toString()).toBe(`${pattern}\n`);
  }
  for (const args of [["three"], ["one", "two"], ["^one$"]]) {
    const run = subtestPatternOf(...args);
    expect(run.exitCode).toBe(2);
    expect(run.stdout.toString()).toBe("");
    expect(run.stderr.toString()).toBe("usage: proof.sh [one|two]\n");
  }
});

host.describe("the live rig driver", () => {
  test("checks a prebuilt driver's actual race flag", () => {
    const dir = scratch();
    const prebuilt = join(dir, "prebuilt");
    const evidence = join(dir, "evidence");
    const driver = join(dir, "driver");
    mkdirSync(prebuilt);
    mkdirSync(evidence);
    writeFileSync(join(dir, "main.go"), "package main\nfunc main() {}\n");
    for (const race of [false, true]) {
      const output = join(dir, race ? "race" : "plain");
      const built = Bun.spawnSync(
        ["go", "build", ...(race ? ["-race"] : []), "-o", output, join(dir, "main.go")],
        { env: { ...process.env, CGO_ENABLED: "1", GOFLAGS: "" }, stdout: "pipe", stderr: "pipe" }
      );
      expect(built.exitCode, built.stderr.toString()).toBe(0);
    }
    const run = (race: boolean) =>
      Bun.spawnSync(
        [
          "bash",
          "-c",
          `set -euo pipefail\nroot=/checkout\nnote() { :; }\nfail() { printf '%s\\n' "$*" >&2; exit 1; }\nbuild_daemon_driver() { echo 'unexpected rebuild' >&2; return 1; }\n${prepare}\nlive_rig_prepare_driver "$DRIVER" "$EVIDENCE"`,
        ],
        {
          env: {
            PATH: process.env.PATH ?? "",
            HOME: dir,
            GOPATH: join(dir, "go"),
            GOMODCACHE: join(dir, "go", "pkg", "mod"),
            LIVE_RIG_PREBUILT: prebuilt,
            DRIVER: driver,
            EVIDENCE: evidence,
            ...(race ? { LEGION_E2E_RACE: "1" } : {}),
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
    copyFileSync(join(dir, "plain"), join(prebuilt, "driver"));
    expect(run(false).exitCode).toBe(0);
    const refused = run(true);
    expect(refused.exitCode).toBe(1);
    expect(refused.stderr.toString()).toContain("requested race detector is absent");
    copyFileSync(join(dir, "race"), join(prebuilt, "driver"));
    const accepted = run(true);
    expect(accepted.exitCode, accepted.stderr.toString()).toBe(0);
    expect(readFileSync(join(evidence, "driver-buildinfo.txt"), "utf8")).toContain("-race=true");
  }, 120_000);
});
