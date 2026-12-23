import { expect, test } from "bun:test";
import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

const verdict = scriptFunctions(join(import.meta.dir, "live-rig.sh"))("live_rig_engine_verdict");
const failed = "    rig_e6_daemon_live_test.go:246: FAIL: after a dropped stop, the daemon read todo\n";
const unknown = "    rig_e6_daemon_live_test.go:233: UNKNOWN: the driver has no fault hook\n";
const subtest = "    --- FAIL: TestEngineContract/v-engine-replay (0.00s)\n";
const rows = [
  ["positive case passed", 0, subtest.replace("FAIL", "PASS"), 0, ""],
  ["positive case skipped", 0, subtest.replace("FAIL", "SKIP"), 3, ""],
  ["requested omission", 1, failed + subtest, 1],
  ["another failure", 1, "    rig_e6_daemon_live_test.go:161: setup failed\n" + subtest, 3],
  ["unreadable control", 1, unknown + subtest, 3],
  ["unreadable positive case", 1, unknown + subtest, 3, ""],
  ["right words but wrong test", 1, failed + subtest.replace("v-engine-replay", "other"), 3],
  ["right words but no failing run", 0, failed, 3],
  ["interrupted run", 2, failed + subtest, 3],
] as const;

for (const [name, driverStatus, log, want, omission = "FAIL: after a dropped stop,"] of rows) {
  test(name, () => {
    const script = `set -euo pipefail\n${verdict}\nprintf '%s' "$3" | live_rig_engine_verdict "$1" TestEngineContract/v-engine-replay "$2"`;
    const run = Bun.spawnSync(["bash", "-c", script, "verdict", String(driverStatus), omission, log]);
    expect(run.exitCode).toBe(want);
  });
}
