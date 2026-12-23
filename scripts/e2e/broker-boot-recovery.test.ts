import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
  writeTree,
} from "./lib/script-functions";

const script = join(import.meta.dir, "broker-boot-recovery.sh");
// The checkout the script's own root names, whose daemon package holds the driver it copies.
const checkout = join(import.meta.dir, "..", "..");
const assignment = scriptAssignments(script);
const fn = scriptFunctions(script);
const helperGuard = nameMissingHelpers(script);
const scratch = temporaryDirectories("broker-boot-recovery-driver");
const daemonDir = "packages/daemon/internal/daemon";

/** The words the script's own bash gives the array or variable NAME, so the list holds each word
 * however the script lays the assignment out. */
function scriptWords(name: string): string[] {
  const result = Bun.spawnSync([
    Bun.which("bash") ?? "bash",
    "-c",
    `${assignment(name)}\nprintf '%s\\n' "\${${name}[@]}"`,
  ]);
  return result.stdout.toString().trimEnd().split("\n");
}

const driverFiles = scriptWords("driver_files");
const [adapterFile] = scriptWords("adapter_file");
// The driver file that keeps each process's output in a logtest.Buffer.
const outputFile = "broker_boot_recovery_infra_live_test.go";

/** Runs install_driver over a scratch tree that holds FILES, and answers the tree, the run's
 * output and its exit. */
function installDriver(files: Record<string, string>) {
  const tree = scratch();
  writeTree(tree, { [`${daemonDir}/daemon.go`]: "package daemon\n", ...files });
  const result = Bun.spawnSync([
    Bun.which("bash") ?? "bash",
    "-c",
    `set -euo pipefail
${helperGuard}
root=${JSON.stringify(checkout)}
${assignment("daemon_dir")}
${assignment("driver_files")}
${assignment("adapter_file")}
${assignment("base_adapter")}
${fn("install_driver")}
install_driver ${JSON.stringify(tree)}`,
  ]);
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { tree, out, err, code: result.exitCode };
}

const copied = (tree: string, file: string) => readFileSync(join(tree, daemonDir, file), "utf8");
const original = (file: string) => readFileSync(join(checkout, daemonDir, file), "utf8");
const treeSyncBuffer = {
  [`${daemonDir}/controller_watch_test.go`]: "package daemon\n\ntype syncBuffer = testlog.Buffer\n",
};

// The base arm and --legion-under-test copy the driver into another commit's tree, which can be
// older than Envoy's public logtest. There the driver must still build, on that tree's own
// syncBuffer, and the rest of the driver stays as the checkout writes it.
describe("install_driver", () => {
  test("points the driver's output at the tree's own syncBuffer where the tree has no packages/envoy/logtest", () => {
    expect(original(outputFile)).toContain('"github.com/sjawhar/envoy/logtest"');
    const run = installDriver(treeSyncBuffer);
    expect(run.code).toBe(0);
    expect(run.out).toBe("base\n");
    expect(run.err).toBe(
      `adapted ${outputFile} to the tree's syncBuffer: the tree has no packages/envoy/logtest\n`
    );
    const adapted = copied(run.tree, outputFile);
    expect(adapted).not.toContain("logtest");
    expect(adapted).toContain("output      *syncBuffer\n");
    expect(adapted).toContain("output: &syncBuffer{}");
    for (const file of driverFiles.filter((file) => file !== outputFile)) {
      expect(copied(run.tree, file)).toBe(original(file));
    }
  });

  test("copies the driver as the checkout writes it where the tree holds packages/envoy/logtest", () => {
    const run = installDriver({ "packages/envoy/logtest/buffer.go": "package logtest\n" });
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    for (const file of driverFiles) expect(copied(run.tree, file)).toBe(original(file));
  });

  // A tree can define supervise.BindingWrite and still predate Envoy's public logtest, so the
  // adapter it takes and the driver's adaptation are chosen apart.
  test("adapts the driver and takes the candidate adapter as the checkout writes it where the tree defines supervise.BindingWrite and has no packages/envoy/logtest", () => {
    const run = installDriver({
      ...treeSyncBuffer,
      "packages/daemon/internal/supervise/secrets.go":
        "package supervise\n\nfunc BindingWrite() bool { return true }\n",
    });
    expect(run.code).toBe(0);
    expect(run.out).toBe("candidate\n");
    expect(run.err).toBe(
      `adapted ${outputFile} to the tree's syncBuffer: the tree has no packages/envoy/logtest\n`
    );
    expect(copied(run.tree, outputFile)).toContain("output: &syncBuffer{}");
    expect(copied(run.tree, adapterFile)).toBe(original(adapterFile));
    for (const file of [...driverFiles, adapterFile]) {
      expect(copied(run.tree, file)).not.toContain('"github.com/sjawhar/envoy/logtest"');
    }
  });

  test("fails, naming why, where the tree has neither packages/envoy/logtest nor a syncBuffer", () => {
    const run = installDriver({});
    expect(run.code).toBe(1);
    expect(run.out).toBe("");
    expect(run.err).toBe(
      "the tree holds neither packages/envoy/logtest nor a syncBuffer of package daemon for the driver's output\n"
    );
  });
});
