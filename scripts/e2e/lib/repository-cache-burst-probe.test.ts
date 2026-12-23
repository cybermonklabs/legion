import { expect } from "bun:test";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const probe = join(import.meta.dir, "..", "repository-cache-burst-probe.sh");
const scratch = temporaryDirectory("repository-cache-burst-probe");
const host = hostGate({ programs: ["bash", "jq", "awk"] });

host.test("the probe's self-test holds every row and ends SELF-TEST pass", () => {
  const run = Bun.spawnSync(["bash", probe, "self-test"], {
    env: { PATH: process.env.PATH ?? "", TMPDIR: scratch },
    stdout: "pipe",
    stderr: "pipe",
  });
  const lines = run.stdout.toString().trimEnd().split("\n");
  expect({
    exitCode: run.exitCode,
    failed: lines.filter((line) => line.startsWith("FAIL ")),
    last: lines.at(-1),
  }).toEqual({ exitCode: 0, failed: [], last: "SELF-TEST pass" });
});
