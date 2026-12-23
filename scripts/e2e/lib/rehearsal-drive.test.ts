import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptFunctions,
  shellQuote,
} from "./script-functions";

// The recovery launcher's rehearsal role: the image's own container runs the drive's wrapper, and
// the harness waits on what that wrapper writes in the pod's shared /coord. Neither container can
// read the other's state, so the wait must end on the wrapper's own records however the drive
// ends, and the drive's output must reach the evidence however the harness ends.

const launcher = join(import.meta.dir, "..", "dispatch-identifier-refusals-recovery.sh");
const fn = scriptFunctions(launcher);
const helperGuard = nameMissingHelpers(launcher);
const scratch = temporaryDirectories("rehearsal-drive-test");
const budget = 5400;
const testName = "TestIdentifierRefusalsRehearsalLive";

/** The drive's wrapper as the launcher hands it to the image's container, with the pod's /coord
 *  and /work under ROOT. */
function wrapper(root: string): string {
  const found = /drive_script = r'''([\s\S]*?)'''/.exec(readFileSync(launcher, "utf8"));
  if (found === null) throw new Error("the launcher holds no drive_script");
  // Each path the wrapper names is under /coord/ or /work/, so the run writes under ROOT alone. One
  // pass, since ROOT itself can hold /work/ (a Job's TMPDIR does).
  expect(found[1]).not.toMatch(/\/(coord|work)(?!\/)/);
  return found[1].replace(/\/(coord|work)\//g, (path) => `${root}${path}`);
}

/** A pod's shared directories under ROOT, and the paths the wrapper reads and writes there. */
type Pod = { root: string; coord: string; dir: string; bin: string; log: string; binding: string };

/** A pod under a fresh ROOT; CHECKOUT says whether the head's test directory, which the wrapper
 *  runs the test from, is there. */
function pod(checkout = true): Pod {
  const root = scratch();
  const dir = join(root, "work/head/packages/envoy/cmd/dispatch");
  mkdirSync(join(root, "coord"));
  mkdirSync(join(root, "work/rehearsal/out"), { recursive: true });
  if (checkout) mkdirSync(dir, { recursive: true });
  return {
    root,
    coord: join(root, "coord"),
    dir,
    bin: join(root, "work/rehearsal/dispatch.test"),
    log: join(root, "work/rehearsal/go-test.log"),
    binding: join(root, "work/rehearsal/image-binding.json"),
  };
}

/**
 * A stand-in of the drive's Go test binary at PATH: it writes its arguments, one a line, to
 * PATH.args and its working directory to PATH.cwd, then runs BODY. On SIGQUIT it prints a
 * goroutine header and exits 2, as the Go runtime does; a script of bun's can take SIGQUIT, which
 * the wrapper's shell starts its background test with ignored, as the Go runtime does too.
 */
function standIn(path: string, body: string): void {
  writeFileSync(
    path,
    `#!${process.execPath}
const { writeFileSync, writeSync } = require("node:fs");
const self = process.argv[1];
writeFileSync(self + ".args", process.argv.slice(2).join("\\n") + "\\n");
writeFileSync(self + ".cwd", process.cwd());
process.on("SIGQUIT", () => {
  writeSync(1, "SIGQUIT: quit\\ngoroutine 1 [running]:\\n");
  process.exit(2);
});
${body}
`,
    { mode: 0o755 }
  );
}
const passes = `writeSync(1, "--- PASS: ${testName} (0.01s)\\nPASS\\n"); process.exit(0);`;
const fails = `writeSync(1, "--- FAIL: ${testName} (0.01s)\\nFAIL\\n"); process.exit(1);`;
const runsOn = `writeFileSync(self + ".started", ""); setInterval(() => {}, 1000);`;

const driveEnv = {
  PATH: process.env.PATH ?? "",
  IDENTIFIER_REFUSALS_RECOVERY_IMAGE: `ghcr.io/example/envoy@sha256:${"1".repeat(64)}`,
  IDENTIFIER_REFUSALS_RECOVERY_INDEX_DIGEST: `sha256:${"2".repeat(64)}`,
  IDENTIFIER_REFUSALS_E2E_DISPATCH_COMMIT: "b".repeat(40),
  POD_UID: "pod-1",
  REHEARSAL_RUN: `^(${testName})$`,
};

/** The harness's start record: the drive's budget in seconds. */
function start(p: Pod, text = `${budget}\n`): void {
  writeFileSync(join(p.coord, "rehearsal-start"), text);
}

/** Runs the wrapper in P to its end; a wrapper that has not ended in 30 s exits 124. */
function drive(p: Pod) {
  const run = Bun.spawnSync(["timeout", "30", "sh", "-c", wrapper(p.root)], { env: driveEnv });
  return { code: run.exitCode, err: run.stderr.toString() };
}

/** Runs the wrapper in P while its test runs on, then stops it as STOP says: the pod's TERM to
 *  the wrapper, or the harness's end. */
function driveStopped(p: Pod, stop: "term" | "harness-done") {
  const command =
    stop === "term" ? 'kill -TERM "$drive"' : `: >${shellQuote(join(p.coord, "harness-done"))}`;
  const run = Bun.spawnSync(
    [
      "timeout",
      "30",
      "bash",
      "-c",
      `sh -c "$1" &
drive=$!
until [ -f ${shellQuote(`${p.bin}.started`)} ]; do sleep 0.1; done
${command}
wait "$drive"`,
      "bash",
      wrapper(p.root),
    ],
    { env: driveEnv }
  );
  return { code: run.exitCode, err: run.stderr.toString() };
}

/** The text of the file NAME in COORD, or undefined where there is none. */
function record(coord: string, name: string): string | undefined {
  const path = join(coord, name);
  return existsSync(path) ? readFileSync(path, "utf8") : undefined;
}

/** The harness's drive_wait over COORD with BOUND; a wait that has not ended in 20 s exits 124. */
function waitFor(coord: string, bound: number) {
  const run = Bun.spawnSync([
    "timeout",
    "20",
    "bash",
    "-c",
    `set -euo pipefail
${helperGuard}
say() { printf '%s\\n' "$*"; }
${fn("drive_wait")}
drive_wait "$1" "$2"`,
    "bash",
    coord,
    String(bound),
  ]);
  const out = run.stdout.toString();
  const err = run.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { code: run.exitCode, out, err };
}

describe("the rehearsal drive's wrapper, as the image's container runs it", () => {
  test("runs the test for the budget the harness wrote, then writes its rc and its exit record", () => {
    const p = pod();
    start(p);
    standIn(p.bin, passes);
    expect(drive(p)).toEqual({ code: 0, err: "" });
    const args = readFileSync(`${p.bin}.args`, "utf8").split("\n");
    expect(args).toContain(`-test.timeout=${budget}s`);
    expect(args).toContain(driveEnv.REHEARSAL_RUN);
    expect(readFileSync(`${p.bin}.cwd`, "utf8")).toBe(realpathSync(p.dir));
    expect(readFileSync(p.log, "utf8")).toContain(`--- PASS: ${testName} (`);
    expect(JSON.parse(readFileSync(p.binding, "utf8"))).toMatchObject({
      image: driveEnv.IDENTIFIER_REFUSALS_RECOVERY_IMAGE,
      container: "rehearsal",
      pod_uid: "pod-1",
    });
    expect(record(p.coord, "rehearsal.rc")).toBe("0\n");
    expect(record(p.coord, "rehearsal.exit")).toBe("0\n");
  });

  test("writes a failing test's status as its rc", () => {
    const p = pod();
    start(p);
    standIn(p.bin, fails);
    expect(drive(p).code).toBe(0);
    expect(record(p.coord, "rehearsal.rc")).toBe("1\n");
    expect(record(p.coord, "rehearsal.exit")).toBe("0\n");
  });

  test("on the pod's TERM ends its test with SIGQUIT, so the log holds the goroutine dump", () => {
    const p = pod();
    start(p);
    standIn(p.bin, runsOn);
    expect(driveStopped(p, "term").code).toBe(0);
    expect(readFileSync(p.log, "utf8")).toContain("SIGQUIT: quit\ngoroutine 1 [running]:");
    expect(record(p.coord, "rehearsal.rc")).toBe("2\n");
    expect(record(p.coord, "rehearsal.exit")).toBe("0\n");
  });

  test("once the harness is done ends its running test the same way", () => {
    const p = pod();
    start(p);
    standIn(p.bin, runsOn);
    expect(driveStopped(p, "harness-done").code).toBe(0);
    expect(readFileSync(p.log, "utf8")).toContain("SIGQUIT: quit\ngoroutine 1 [running]:");
    expect(record(p.coord, "rehearsal.rc")).toBe("2\n");
    expect(record(p.coord, "rehearsal.exit")).toBe("0\n");
  });

  test("refuses a start record that holds no whole number of seconds, writing no rc", () => {
    const p = pod();
    start(p, "soon\n");
    standIn(p.bin, passes);
    const run = drive(p);
    expect(run.code).toBe(1);
    expect(run.err).toContain("holds no whole number of seconds");
    expect(existsSync(`${p.bin}.args`)).toBe(false);
    expect(record(p.coord, "rehearsal.rc")).toBeUndefined();
    expect(record(p.coord, "rehearsal.exit")).toBe("1\n");
  });
});

describe("the harness's wait for the drive (drive_wait)", () => {
  test("ends on the drive's rc", () => {
    const p = pod();
    writeFileSync(join(p.coord, "rehearsal.rc"), "0\n");
    expect(waitFor(p.coord, budget + 60)).toEqual({ code: 0, out: "", err: "" });
  });

  // The must-fail control: a drive whose wrapper ends before its test binary does, here for want
  // of the head's checkout, leaves no rc, and the wait ends on its exit record well inside its
  // bound and fails naming it. A wait that read the rc alone would run out its bound.
  test("ends at a drive that exits without its rc, failing by name", () => {
    const p = pod(false);
    start(p);
    standIn(p.bin, passes);
    expect(drive(p).code).not.toBe(0);
    const status = record(p.coord, "rehearsal.exit")?.trim();
    expect(status).toMatch(/^[1-9][0-9]*$/);
    expect(record(p.coord, "rehearsal.rc")).toBeUndefined();
    expect(waitFor(p.coord, 3600)).toEqual({
      code: 1,
      out: `rehearsal: the drive's container ended with status ${status} and wrote no rc\n`,
      err: "",
    });
  });

  test("fails by name at its bound when the drive has written neither record", () => {
    const p = pod();
    expect(waitFor(p.coord, 1)).toEqual({
      code: 1,
      out: "rehearsal: the drive wrote neither its rc nor its exit record in 1s\n",
      err: "",
    });
  });
});

describe("the drive's evidence (drive_evidence)", () => {
  /** drive_evidence over P's coord, copying from P's /work/rehearsal into a fresh evidence
   *  directory, whose path it answers beside the run. */
  function evidence(p: Pod) {
    const to = join(scratch(), "rehearsal");
    const run = Bun.spawnSync([
      "timeout",
      "20",
      "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
say() { printf '%s\\n' "$*"; }
${fn("drive_evidence")}
drive_evidence "$@"`,
      "bash",
      p.coord,
      join(p.root, "work/rehearsal"),
      to,
    ]);
    const out = run.stdout.toString();
    const err = run.stderr.toString();
    expectNoMissingHelpers(out, err);
    return { code: run.exitCode, out, err, to };
  }

  /** A drive's output in P: two records of its out directory, its log and its image binding. */
  function output(p: Pod): void {
    mkdirSync(join(p.root, "work/rehearsal/out/rows"));
    writeFileSync(join(p.root, "work/rehearsal/out/rows/r01-a.json"), "{}\n");
    writeFileSync(join(p.root, "work/rehearsal/out/rehearsal-report.json"), '{"passed":false}\n');
    writeFileSync(p.log, "SIGQUIT: quit\n");
    writeFileSync(p.binding, '{"container":"rehearsal"}\n');
  }

  test("copies the out directory, the log, the binding and the coord records", () => {
    const p = pod();
    output(p);
    start(p);
    writeFileSync(join(p.coord, "rehearsal.rc"), "2\n");
    writeFileSync(join(p.coord, "rehearsal.exit"), "0\n");
    const run = evidence(p);
    expect({ code: run.code, out: run.out, err: run.err }).toEqual({ code: 0, out: "", err: "" });
    const copied = (name: string) => readFileSync(join(run.to, name), "utf8");
    expect(copied("rows/r01-a.json")).toBe("{}\n");
    expect(copied("rehearsal-report.json")).toBe('{"passed":false}\n');
    expect(copied("go-test.log")).toBe("SIGQUIT: quit\n");
    expect(copied("image-binding.json")).toBe('{"container":"rehearsal"}\n');
    expect(copied("rehearsal-start")).toBe(`${budget}\n`);
    expect(copied("rehearsal.rc")).toBe("2\n");
    expect(copied("rehearsal.exit")).toBe("0\n");
  });

  test("copies the log of a drive that ended without its rc", () => {
    const p = pod();
    output(p);
    start(p);
    writeFileSync(join(p.coord, "rehearsal.exit"), "2\n");
    const run = evidence(p);
    expect(run.code).toBe(0);
    expect(readFileSync(join(run.to, "go-test.log"), "utf8")).toBe("SIGQUIT: quit\n");
    expect(existsSync(join(run.to, "rehearsal.rc"))).toBe(false);
    expect(readFileSync(join(run.to, "rehearsal.exit"), "utf8")).toBe("2\n");
  });
});
