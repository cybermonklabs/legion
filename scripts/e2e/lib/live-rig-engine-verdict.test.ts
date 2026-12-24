import { expect, test } from "bun:test";
import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

const verdict = scriptFunctions(join(import.meta.dir, "live-rig.sh"))("live_rig_engine_verdict");
const failure = (code: string) => `    rig_e6_daemon_live_test.go:246: ENGINE_CASE_FAIL ${code}: observed wrong run epoch\n`;
const unknown = "    rig_e6_daemon_live_test.go:233: UNKNOWN: the driver has no fault hook\n";
const subtest = "    --- FAIL: TestEngineContract/v-engine-replay (0.00s)\n";
const rows = [
  ["positive case passed", 0, subtest.replace("FAIL", "PASS"), 0, ""],
  ["positive case skipped", 0, subtest.replace("FAIL", "SKIP"), 3, ""],
  ["observed positive regression", 1, failure("omit-retained-publication") + subtest, 1, ""],
  ["fixture-only positive failure", 1, "    fixture.go:161: setup failed\n" + subtest, 3, ""],
  ["requested omission", 1, failure("omit-retained-publication") + subtest, 1],
  ["wrong omission", 1, failure("omit-status-answer") + subtest, 3],
  ["diagnostic prose is not a verdict", 1, "    fixture.go:161: FAIL: after a dropped stop, the daemon read todo\n" + subtest, 3],
  ["unreadable control", 1, unknown + subtest, 3],
  ["unreadable positive case", 1, unknown + subtest, 3, ""],
  ["right code but wrong test", 1, failure("omit-retained-publication") + subtest.replace("v-engine-replay", "other"), 3],
  ["right code but no failing run", 0, failure("omit-retained-publication"), 3],
  ["interrupted run", 2, failure("omit-retained-publication") + subtest, 3],
] as const;

for (const [name, driverStatus, log, want, omission = "omit-retained-publication"] of rows) {
  test(name, () => {
    const script = `set -euo pipefail\n${verdict}\nprintf '%s' "$3" | live_rig_engine_verdict "$1" TestEngineContract/v-engine-replay "$2"`;
    const run = Bun.spawnSync(["bash", "-c", script, "verdict", String(driverStatus), omission, log]);
    expect(run.exitCode).toBe(want);
  });
}
