import { expect, test } from "bun:test";
import { join } from "node:path";

const root = join(import.meta.dir, "../../..");

test("await_start leaves the caller's start time visible to its EXIT trap", () => {
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail
root=$1
. "$root/scripts/e2e/lib/rig.sh"
fail() { printf '%s\\n' "$*" >&2; exit 1; }
started=123456
trap 'printf "start time: %s\\n" "$started"' EXIT
await_start service "$$" 0 "the service" false`,
    "rig-test",
    root,
  ]);
  expect(result.exitCode).toBe(1);
  expect(result.stdout.toString()).toBe("start time: 123456\n");
  expect(result.stderr.toString()).toBe("timed out after 0s waiting for the service\n");
});
