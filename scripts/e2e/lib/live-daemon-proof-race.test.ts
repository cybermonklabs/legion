import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const scratch = temporaryDirectories("live-daemon-proof-race");
const host = hostGate({ programs: ["bash"] });
const build = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"))("build_daemon_driver");

host.describe("the live daemon driver", () => {
  test("adds the race detector only when requested", () => {
    const dir = scratch();
    writeFileSync(join(dir, "go"), "#!/bin/sh\nprintf '%s\\n' \"$@\"\n", { mode: 0o755 });
    const run = (race: boolean) => {
      const result = Bun.spawnSync(
        ["bash", "-c", `set -euo pipefail\nroot=/checkout\n${build}\nbuild_daemon_driver /driver`],
        {
          env: {
            PATH: `${dir}:${process.env.PATH ?? ""}`,
            ...(race ? { LEGION_E2E_RACE: "1" } : {}),
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      expect(result.exitCode).toBe(0);
      expect(result.stderr.toString()).toBe("");
      return result.stdout.toString().trim().split("\n");
    };
    expect(run(false)).not.toContain("-race");
    expect(run(true)).toContain("-race");
  });
});
