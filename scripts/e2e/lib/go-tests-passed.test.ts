import { describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

// lib/go-tests-passed.sh's go_tests_passed, and two of the live proofs that read a Go test's
// result with it. `go test`, and a test binary `go test -c` built, exits 0 when its -run pattern
// matches no test and when the test it runs skips, so a proof that reads the exit status alone
// passes having proved nothing. Each proof passes only when the run printed each test's own
// `--- PASS: <name> (` line, and a non-zero exit fails it first. The rows drive the real
// function, controller-sweep-kind.sh's drive taken with the script's own fail, and the whole of
// dispatch-broker.sh.
// Stand-ins of docker, go, psql, python3 and the Go test binary print what each row names, so no
// row runs a real go, docker or database.

const e2e = join(import.meta.dir, "..");
const lib = join(import.meta.dir, "go-tests-passed.sh");
const scratch = temporaryDirectories("go-tests-passed-test");

/** LINES as a program prints them, one a line. */
function text(lines: readonly string[]): string {
  return lines.map((line) => `${line}\n`).join("");
}

/** Writes the bash program BODY at PATH, executable. */
function program(path: string, body: string): void {
  writeFileSync(path, `#!/usr/bin/env bash\n${body}\n`, { mode: 0o755 });
}

/**
 * A stand-in of a Go test binary, or of go itself, at PATH: as its first act it writes its
 * arguments, one a line, to PATH.args; it prints LINES and exits with STATUS.
 */
function standIn(path: string, lines: readonly string[], status: number) {
  writeFileSync(`${path}.out`, text(lines));
  program(
    path,
    `printf '%s\\n' "$@" >${JSON.stringify(`${path}.args`)}
cat ${JSON.stringify(`${path}.out`)}
exit ${status}`
  );
  return {
    path,
    args: () => readFileSync(`${path}.args`, "utf8").split("\n").slice(0, -1),
  };
}

/** The argument that follows FLAG in ARGS. */
function argumentAfter(args: readonly string[], flag: string): string | undefined {
  const at = args.indexOf(flag);
  return at === -1 ? undefined : args[at + 1];
}

/** The one line of OUTPUT that starts with PREFIX. */
function lineStarting(output: string, prefix: string): string {
  const found = output.split("\n").filter((line) => line.startsWith(prefix));
  expect(found).toHaveLength(1);
  return found[0];
}

// What a test binary run with -test.v prints when its -test.run matches no test, and exits 0.
const noTestsRan = ["testing: warning: no tests to run", "PASS"];

describe("go_tests_passed", () => {
  const name = "TestAFixtureLive";

  /**
   * go_tests_passed, sourced as each proof sources it, called with LOG as given and NAMES;
   * OPTIONS name the child's working directory and give its stdin.
   */
  function call(
    log: string,
    names: readonly string[],
    options: { cwd?: string; stdin?: Buffer } = {}
  ) {
    const run = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail\n. ${JSON.stringify(lib)}\ngo_tests_passed "$@"`,
        "bash",
        log,
        ...names,
      ],
      { env: { PATH: process.env.PATH ?? "" }, ...options }
    );
    return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
  }

  /** go_tests_passed, sourced as each proof sources it, on a log holding LINES. */
  function passed(lines: readonly string[], ...names: string[]) {
    const log = join(scratch(), "go-test.log");
    writeFileSync(log, text(lines));
    return call(log, names);
  }

  test("refuses a run whose -run matched no test, which exits 0, naming the test alone", () => {
    expect(passed(noTestsRan, name)).toEqual({ code: 1, out: `${name}\n`, err: "" });
  });

  test("refuses a test that skipped", () => {
    expect(passed([`--- SKIP: ${name} (0.00s)`], name)).toEqual({
      code: 1,
      out: `${name}\n`,
      err: "",
    });
  });

  test("refuses the PASS line of a test whose name only starts with the name", () => {
    const longer = [`=== RUN   ${name}Extra`, `--- PASS: ${name}Extra (0.01s)`, "PASS"];
    expect(passed(longer, name)).toEqual({ code: 1, out: `${name}\n`, err: "" });
  });

  test("refuses a subtest's indented PASS line of the same name", () => {
    const subtest = [
      "=== RUN   TestAParentLive",
      `    --- PASS: ${name} (0.01s)`,
      "--- PASS: TestAParentLive (0.01s)",
      "PASS",
    ];
    expect(passed(subtest, name)).toEqual({ code: 1, out: `${name}\n`, err: "" });
  });

  test("accepts the test's own PASS line among the run's other lines, printing nothing", () => {
    const run = [
      `=== RUN   ${name}`,
      "    fixture_live_test.go:12: the fixture step held",
      `--- PASS: ${name} (0.01s)`,
      "PASS",
    ];
    expect(passed(run, name)).toEqual({ code: 0, out: "", err: "" });
  });

  test("names only the test that printed no PASS line when the other did", () => {
    const second = "TestASecondFixtureLive";
    const first = [`=== RUN   ${name}`, `--- PASS: ${name} (0.01s)`, "PASS"];
    expect(passed(first, name, second)).toEqual({ code: 1, out: `${second}\n`, err: "" });
  });

  test("refuses a call that names no test, with exit 2", () => {
    expect(passed([`--- PASS: ${name} (0.01s)`])).toEqual({
      code: 2,
      out: "",
      err: "go_tests_passed: name at least one test\n",
    });
  });

  // An empty NAME's line, `--- PASS:  (`, is one no run prints, so it is missing from every log;
  // a proof whose TEST came through empty runs -test.run '^$', which matches no test and exits 0.
  test("refuses an empty name on a run whose -run matched no test", () => {
    expect(passed(noTestsRan, "").code).not.toBe(0);
  });

  test("refuses an empty name beside a name whose PASS line the run printed", () => {
    expect(passed([`--- PASS: ${name} (0.01s)`, "PASS"], name, "").code).not.toBe(0);
  });

  // awk reads an operand of the form name=value as a variable to set and then reads its stdin, so
  // a LOG handed to awk as an operand would be judged by the caller's stdin.
  test("refuses a log at a path awk reads as an assignment while its stdin holds the PASS line", () => {
    const cwd = scratch();
    mkdirSync(join(cwd, "run=1"));
    writeFileSync(join(cwd, "run=1", "proof.log"), text(noTestsRan));
    const stdin = Buffer.from(text([`--- PASS: ${name} (0.01s)`]));
    expect(call("run=1/proof.log", [name], { cwd, stdin })).toEqual({
      code: 1,
      out: `${name}\n`,
      err: "",
    });
  });

  test("refuses a log that does not exist, naming the test, and the shell names the log", () => {
    const log = join(scratch(), "go-test.log");
    const { code, out, err } = call(log, [name]);
    expect({ code, out }).toEqual({ code: 1, out: `${name}\n` });
    expect(err).toContain(log);
  });
});

describe("controller-sweep-kind.sh's drive", () => {
  const script = join(e2e, "controller-sweep-kind.sh");
  const fn = scriptFunctions(script);
  const helperGuard = nameMissingHelpers(script);
  const testName = "TestTheControllerOrphanSweepLive";
  // docker runs the driver in a container whose command is `sh -c '<script>' BINARY TEST`. The
  // stand-in drops docker's own arguments up to that sh and runs the rest with the host's sh, so
  // the script's own container command execs the stand-in driver with the pattern it builds. Its
  // read of eth0's address fails on a host with no `ip` or no eth0, which leaves only
  // LEGION_E2E_STREAM_HOST empty, and the stand-in driver reads no variable.
  const docker = `while [ "$#" -gt 0 ] && [ "$1" != sh ]; do shift; done
[ "$#" -gt 0 ] || { echo "the docker stand-in found no sh command to run" >&2; exit 125; }
shift
exec sh "$@"`;

  /** The script's drive, run as the sweep check runs it, over a driver that prints LINES and
   *  exits with STATUS. */
  function drive(lines: readonly string[], status: number) {
    const dir = scratch();
    const bin = join(dir, "bin");
    const work = join(dir, "work");
    mkdirSync(bin);
    mkdirSync(work);
    program(join(bin, "docker"), docker);
    const driver = standIn(join(dir, "controller-sweep.test"), lines, status);
    const run = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail
${helperGuard}
. ${JSON.stringify(lib)}
${fn("fail")}
${fn("drive")}
work=${JSON.stringify(work)} driver=fixture-sweep-driver pg=fixture-sweep-pg kind_context=kind-fixture
image=example.invalid/legion-worker@sha256:${"0".repeat(64)}
check=sweep
drive kept "$1" 'the driver'`,
        "bash",
        driver.path,
      ],
      { env: { PATH: `${bin}:${process.env.PATH ?? ""}` } }
    );
    const out = run.stdout.toString();
    const err = run.stderr.toString();
    expectNoMissingHelpers(out, err);
    return { code: run.exitCode, out, err, driver, log: join(work, "driver-kept.log") };
  }

  test("fails a driver that exits 0 with no PASS line, naming the test", () => {
    const run = drive(noTestsRan, 0);
    expect(run.code).toBe(1);
    expect(lineStarting(run.err, "FAIL sweep: ")).toContain(testName);
  });

  test("passes a driver that prints its test's PASS line, and runs the test it reads", () => {
    const lines = [`=== RUN   ${testName}`, `--- PASS: ${testName} (0.01s)`, "PASS"];
    const run = drive(lines, 0);
    expect(run.code).toBe(0);
    expect(run.err).not.toContain("FAIL");
    expect(readFileSync(run.log, "utf8")).toContain(text(lines));
    expect(argumentAfter(run.driver.args(), "-test.run")).toBe(`^${testName}$`);
  });

  test("fails a driver that exits non-zero on its status, though it printed the PASS line", () => {
    const run = drive([`=== RUN   ${testName}`, `--- PASS: ${testName} (0.01s)`, "FAIL"], 1);
    expect(run.code).toBe(1);
    expect(lineStarting(run.err, "FAIL sweep: ")).toBe("FAIL sweep: the driver failed");
  });
});

describe("dispatch-broker.sh", () => {
  const script = join(e2e, "dispatch-broker.sh");
  const k2 = "TestTheDaemonWritesAsItselfOnlyInItsProject";
  const k4 = "TestARoleWritesEveryKindWithItsOwnToken";
  const k3 = "TestEveryClientRenewsAndStopsOnARefusal";
  const c2 = "TestTheProxyServesAToolRunWithOneTradeForEachRenewal";
  const controller = "TestBrokerDaemonPublishesProjectController";
  const held = [
    "TestAPaneBearerProvesNoBridgeSessionToHeldReports",
    "TestHeldReportsAndTheMirrorGapReplyUnderEachCredential",
    "TestAnExpiredOrAnotherSessionsBrokerTokenChangesNoHoldLive",
    "TestHeldReportsChangeNoRecoveryReceiptOrGoneDeadlineDecisionLive",
    "TestHeldReportsRollOutBehindDispatch",
  ];
  // TestHeldReportsRollOutBehindDispatch runs main's builds, which these name, so the script
  // builds none from the merge base and the stand-in go runs as each other mode's does.
  const heldBuilds = {
    LEGION_E2E_HELD_BASE_DISPATCH: "/nonexistent/envoy-dispatch",
    LEGION_E2E_HELD_BASE_LEGION: "/nonexistent/legion",
  };
  const modeNames = [
    "LEGION_E2E_TOKEN_RENEWAL",
    "LEGION_E2E_PROXY",
    "LEGION_E2E_HELD",
    "LEGION_E2E_CONTROLLER",
  ];
  const goTestNoneRan = [
    ...noTestsRan,
    "ok  \tgithub.com/sjawhar/legion/daemon/internal/daemon\t0.019s [no tests to run]",
  ];
  /** What go test -v prints when each of TESTS passed. */
  const goTestPassed = (...tests: string[]) => [
    ...tests.flatMap((name) => [`=== RUN   ${name}`, `--- PASS: ${name} (0.01s)`]),
    "PASS",
    "ok  \tgithub.com/sjawhar/legion/daemon/internal/daemon\t0.042s",
  ];

  /** The whole script, in the mode MODE sets, over a go that prints LINES and exits with STATUS,
   *  a psql that answers nothing, and a python3 that answers lib/loopback-dsn.py with the host a
   *  loopback DSN names. */
  function broker(lines: readonly string[], status: number, mode: Record<string, string> = {}) {
    const dir = scratch();
    const bin = join(dir, "bin");
    const tmp = join(dir, "tmp");
    mkdirSync(bin);
    mkdirSync(tmp);
    const go = standIn(join(bin, "go"), lines, status);
    program(join(bin, "psql"), "exit 0");
    program(join(bin, "python3"), "echo 127.0.0.1");
    const env: Record<string, string> = {};
    for (const [name, value] of Object.entries(process.env)) {
      if (value !== undefined && !modeNames.includes(name)) env[name] = value;
    }
    Object.assign(env, mode, {
      // The bun that runs this file, after the stand-ins: the script's tool check asks for one.
      PATH: `${bin}:${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
      TMPDIR: tmp,
      LEGION_TEST_PG_DSN: "postgres://fixture@127.0.0.1:1/fixture?sslmode=disable",
    });
    const run = Bun.spawnSync(["bash", script], { env });
    return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString(), go };
  }

  const modes: { mode: string; env: Record<string, string>; tests: string[] }[] = [
    { mode: "the default mode", env: {}, tests: [k2, k4, controller] },
    { mode: "LEGION_E2E_TOKEN_RENEWAL=1", env: { LEGION_E2E_TOKEN_RENEWAL: "1" }, tests: [k3] },
    {
      mode: "LEGION_E2E_PROXY=1, which wins over LEGION_E2E_TOKEN_RENEWAL=1",
      env: { LEGION_E2E_TOKEN_RENEWAL: "1", LEGION_E2E_PROXY: "1" },
      tests: [c2],
    },
    {
      mode: "LEGION_E2E_HELD=1, which wins over LEGION_E2E_TOKEN_RENEWAL=1 and LEGION_E2E_PROXY=1",
      env: {
        LEGION_E2E_TOKEN_RENEWAL: "1",
        LEGION_E2E_PROXY: "1",
        LEGION_E2E_HELD: "1",
        ...heldBuilds,
      },
      tests: held,
    },
    {
      mode: "LEGION_E2E_CONTROLLER=1, which wins over the other selectors",
      env: {
        LEGION_E2E_TOKEN_RENEWAL: "1",
        LEGION_E2E_PROXY: "1",
        LEGION_E2E_HELD: "1",
        LEGION_E2E_CONTROLLER: "1",
      },
      tests: [controller],
    },
  ];

  for (const { mode, env, tests } of modes) {
    test(`fails a go test that exits 0 with no PASS line in ${mode}, naming each test`, () => {
      const run = broker(goTestNoneRan, 0, env);
      expect(run.code).toBe(1);
      const failed = lineStarting(run.err, "FAIL tests: ");
      for (const name of tests) expect(failed).toContain(name);
    });

    test(`passes a go test that prints each PASS line in ${mode}, running those tests alone`, () => {
      const run = broker(goTestPassed(...tests), 0, env);
      expect(run.code).toBe(0);
      expect(run.err).not.toContain("FAIL");
      expect(argumentAfter(run.go.args(), "-run")).toBe(`^(${tests.join("|")})$`);
    });
  }

  test("fails a default run whose second test printed no PASS line, naming it alone", () => {
    const run = broker(goTestPassed(k2, controller), 0);
    expect(run.code).toBe(1);
    const failed = lineStarting(run.err, "FAIL tests: ");
    expect(failed).toContain(k4);
    expect(failed).not.toContain(k2);
    expect(failed).not.toContain(controller);
  });

  test("ends with go test's own status when go test fails, though it printed each PASS line", () => {
    const run = broker(goTestPassed(k2, k4, controller), 3);
    expect(run.code).toBe(3);
  });
});
