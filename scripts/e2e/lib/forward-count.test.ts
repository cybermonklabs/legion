import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// scripts/e2e/forward-count.sh, a tool a person runs for INFRA-5581's checks, reads the operator's
// Dispatch first, through `bun scripts/e2e/lib/operator-dispatch.ts`, before it reads GitHub or the
// transcript store. This row runs the script where no envoy.json and no DISPATCH_* variable
// configures Dispatch, with stubs of gh and tq that fail if run, so the run ends at that read. The
// helper answers that Dispatch is off, and the script prints it as its UNKNOWN line and exits 2.
// A script whose helper is missing fails the same read in another way ("lib/operator-dispatch.ts
// failed"), which tells the person nothing about their Dispatch, and this row fails.

const root = join(import.meta.dir, "..", "..", "..");
const script = join(root, "scripts", "e2e", "forward-count.sh");
const scratch = temporaryDirectories("forward-count");

test("with no Dispatch configured, forward-count.sh says Dispatch is off and reads nothing else", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const home = join(dir, "home");
  const cwd = join(dir, "cwd");
  for (const d of [bin, home, cwd]) mkdirSync(d);
  for (const tool of ["gh", "tq"]) {
    writeFileSync(join(bin, tool), `#!/bin/sh\necho "the stub ${tool} ran: $*" >&2\nexit 9\n`);
    chmodSync(join(bin, tool), 0o755);
  }
  const bun = hostTool("bun");
  const jq = hostTool("jq");
  if (bun === null || jq === null)
    throw new Error("bun and jq must be on PATH: the script runs both");
  const run = Bun.spawnSync(
    ["bash", script, "--from", "2026-12-02", "--projects", "INFRA", "--out", join(dir, "out")],
    {
      cwd,
      env: {
        HOME: home,
        XDG_CONFIG_HOME: join(home, ".config"),
        TMPDIR: dir,
        PATH: [bin, dirname(bun), dirname(jq), "/usr/bin", "/bin"].join(":"),
      },
    }
  );
  const stdout = run.stdout.toString();
  const stderr = run.stderr.toString();
  expect({ code: run.exitCode, stdout, stderr }).toEqual({
    code: 2,
    stdout: `UNKNOWN: no envoy.json at ${join(home, ".config", "legion", "envoy.json")}: Dispatch is off\n`,
    stderr: "",
  });
});
