import { expect } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const { test } = hostGate({ programs: ["bash", "find", "cp"] });
const lib = join(import.meta.dir, "dispatch-driver.sh");
const scratch = temporaryDirectories("dispatch-driver-test");

/** The files the drivers keep, each with bytes of its own. */
const kept = {
  "e2e/test-results/a/results.json": '{"status":"passed"}\n',
  "e2e/test-results/b/error-context.md": "# Page snapshot\n",
  "e2e/test-results/c/trace.zip": "trace archive\n",
};

/** A dispatch package whose results hold the kept files and two the drivers do not keep. */
function dispatchPackage() {
  const dir = scratch("package");
  const files = {
    ...kept,
    "e2e/test-results/d/video.webm": "webm",
    "e2e/test-results/e/screenshot.png": "png",
  };
  for (const [file, bytes] of Object.entries(files)) {
    mkdirSync(dirname(join(dir, file)), { recursive: true });
    writeFileSync(join(dir, file), bytes);
  }
  return dir;
}

/** Calls dispatch_driver_keep_results as dispatch_driver_log_check does: on the left of `||`,
 * where `set -e` does not stop the function at a failed command. */
function keepResults(dir: string, dest: string) {
  const run = Bun.spawnSync([
    "bash",
    "-c",
    'set -euo pipefail; . "$1"; rc=0; dispatch_driver_keep_results "$2" "$3" || rc=$?; exit "$rc"',
    "bash",
    lib,
    dir,
    dest,
  ]);
  return { code: run.exitCode, err: run.stderr.toString() };
}

/** Every regular file under `root`, relative to it. */
function filesUnder(root: string) {
  const paths = readdirSync(root, { recursive: true, encoding: "utf8" });
  return paths.filter((path) => statSync(join(root, path)).isFile()).sort();
}

test("copies the JSON results, error contexts and traces with their paths, and nothing else", () => {
  const dir = dispatchPackage();
  const dest = join(scratch("out"), "results");
  expect(keepResults(dir, dest)).toEqual({ code: 0, err: "" });
  expect(filesUnder(dest)).toEqual(Object.keys(kept).sort());
  for (const file of Object.keys(kept)) {
    expect(readFileSync(join(dest, file))).toEqual(readFileSync(join(dir, file)));
  }
});

test("returns nonzero when a file cannot be copied into DEST", () => {
  const dir = dispatchPackage();
  const dest = scratch("out");
  writeFileSync(join(dest, "e2e"), "a regular file where cp --parents makes a directory\n");
  expect(keepResults(dir, dest).code).not.toBe(0);
});

test("returns nonzero when DEST cannot be created", () => {
  const dir = dispatchPackage();
  const file = join(scratch("out"), "file");
  writeFileSync(file, "a regular file where mkdir -p makes a directory\n");
  expect(keepResults(dir, join(file, "dest")).code).not.toBe(0);
});
