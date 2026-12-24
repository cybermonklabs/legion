import { caseHookTimeout } from "../../../bazel/bun/case-hook";

const caseHookBudget1 = caseHookTimeout({
  "//packages/pi-legion:bun_test_replay": 300000,
});

import { afterAll } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";

const ownedNames = ["OMP_PROFILE", "PI_PROFILE", "PI_CODING_AGENT_DIR", "XDG_STATE_HOME"];
const restore = captureEnvironment(ownedNames);
const state = mkdtempSync(path.join(tmpdir(), "pi-legion-omp-state-"));
const removeState = () => rmSync(state, { recursive: true, force: true });
afterAll(removeState, caseHookBudget1);
mkdirSync(path.join(state, "omp"));
for (const name of ownedNames) delete process.env[name];
process.env.XDG_STATE_HOME = state;
const { getLogsDir } = await import("@oh-my-pi/pi-utils");
restore();

const logs = getLogsDir();
const owned = path.join(state, "omp", "logs");
if (logs !== owned) {
  removeState();
  throw new Error(
    `Oh My Pi's log directory is ${logs}, not this run's ${owned}: a .env file Oh My Pi reads ` +
      "as it loads (the home's, its config root's, its agent directory's or the working " +
      "directory's) may set PI_CODING_AGENT_DIR"
  );
}
