import { expect } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const programs = ["bash", "tar", "gzip", "sleep"];
const { test } = hostGate({ programs });
const scratch = temporaryDirectories("structural-witness-job-test");
const driverPath = join(import.meta.dir, "..", "structural-witness-job.sh");
const driver = readFileSync(driverPath, "utf8");

/** `text` cut from its first `from` to its first `to` after that, which must both be there. */
function between(text: string, from: string, to: string): string {
  const start = text.indexOf(from);
  if (start === -1) throw new Error(`${driverPath} holds no ${JSON.stringify(from)}`);
  const end = text.indexOf(to, start + from.length);
  if (end === -1)
    throw new Error(`${driverPath} holds no ${JSON.stringify(to)} after ${JSON.stringify(from)}`);
  return text.slice(start + from.length, end);
}

/**
 * What each Job's script runs before its first step, as the driver writes it: the two libraries,
 * then the heredoc IN_JOB_SCRIPT up to its cache code, which defines every step function, with the
 * Job's /work moved to `$SWJ_TEST_W`. The results upload is a no-op.
 */
const prelude = (() => {
  const inJob = between(
    between(driver, "<< 'IN_JOB_SCRIPT' || true\n", "\nIN_JOB_SCRIPT\n"),
    "",
    '[ -z "$SWJ_CACHE_BUCKET" ] || mkdir -p "$CACHE"'
  );
  if (!inJob.includes("\nW=/work\n"))
    throw new Error(`${driverPath}'s in-Job script sets no W=/work`);
  const libraries = ["dispatch-driver.sh", "structural-witness-cache.sh"].map((file) =>
    readFileSync(join(import.meta.dir, file), "utf8")
  );
  return [
    ...libraries,
    inJob.replace("\nW=/work\n", "\nW=$SWJ_TEST_W\n"),
    "structural_witness_upload() { :; }\n",
  ].join("\n");
})();

/** The driver's own line for a step, without its `|| exit 2`. */
function stepLine(pattern: RegExp): string {
  const line = driver.split("\n").find((each) => pattern.test(each));
  if (line === undefined) throw new Error(`${driverPath} holds no line that matches ${pattern}`);
  return line.trim().replace(/ \|\| exit 2$/, "");
}
// A step line is found whether or not it is bounded, so a driver whose build lost its bound still
// runs that build here, and its row fails on what the step did rather than on a missing line.
const headBuild = stepLine(/^\s*structural_witness_(bounded_)?step head-build /);
const baseBuild = stepLine(/^\s*structural_witness_(bounded_)?step base-build /);
const install = stepLine(/^structural_witness_step install /);

/** How long one run may take: a build whose bound is gone ends here, not at its stand-in's sleep. */
const runMs = 60_000;

interface Run {
  out: string;
  log: (step: string) => string;
  seconds: number;
}

/** `body` after the prelude in a Job's shell over `work`, with `stub` first on PATH. */
function run(work: string, stub: string, body: string): Run {
  const started = performance.now();
  const result = Bun.spawnSync(["bash", "-c", `${prelude}\n${body}`], {
    env: {
      PATH: `${stub}:${process.env.PATH ?? ""}`,
      SWJ_TEST_W: work,
      SWJ_REPOSITORY_URL: "https://github.com/o/r.git",
      SWJ_COMMIT: "c".repeat(40),
      SWJ_BASE: "b".repeat(40),
      SWJ_SIDE: "head",
      SWJ_PROCESSES: "1",
      SWJ_SHARD: "1",
      SWJ_SHARDS: "1",
      SWJ_GREP: "",
      SWJ_BUCKET: "bucket",
      SWJ_OBJECT: "object",
      SWJ_DEADLINE: "10800",
    },
    stdout: "pipe",
    stderr: "pipe",
    timeout: runMs,
  });
  return {
    out: result.stdout.toString() + result.stderr.toString(),
    log: (step) => {
      const file = join(work, "out", `${step}.log`);
      return existsSync(file) ? readFileSync(file, "utf8") : "";
    },
    seconds: (performance.now() - started) / 1000,
  };
}

/** A directory of stand-ins, each `name` a shell script of `text`. */
function stubs(work: string, scripts: Record<string, string>): string {
  const dir = join(work, "stub");
  mkdirSync(dir, { recursive: true });
  for (const [name, text] of Object.entries(scripts)) {
    writeFileSync(join(dir, name), `#!/usr/bin/env bash\n${text}\n`);
    chmodSync(join(dir, name), 0o755);
  }
  return dir;
}

/** A build step as the driver runs it, with GO_BUILD_SECONDS lowered to `seconds`. The base build
 *  runs the checkout's packages/envoy/scripts/build-dispatch-build.sh, here a stand-in that runs
 *  `go build`, so both builds reach the same `go` stand-in. */
const buildAt = (step: "head-build" | "base-build", seconds: number) =>
  [
    'echo "bound: $GO_BUILD_SECONDS"',
    `GO_BUILD_SECONDS=${seconds}`,
    'mkdir -p "$SRC/packages/envoy/scripts"',
    `printf '%s\\n' '#!/usr/bin/env bash' 'while [ $# -gt 0 ]; do if [ "$1" = --out ]; then mkdir -p "$2" && echo "$SWJ_BASE" > "$2/COMMIT"; fi; shift; done' 'exec go build -o /dev/null ./cmd/dispatch' > "$SRC/packages/envoy/scripts/build-dispatch-build.sh"`,
    'chmod +x "$SRC/packages/envoy/scripts/build-dispatch-build.sh"',
    `${step === "head-build" ? headBuild : baseBuild}; echo "returned $?"`,
  ].join("\n");

/** A `go` that writes its pid to <work>/go.pid as its first act, then stalls as `name`. */
const stallingGo = (work: string, name: string) => ({
  go: `echo $$ > ${join(work, "go.pid")}\nexec -a ${name} sleep 600`,
});

/** Whether the process of the pid in `file` is still there as `name`, which is killed if so. */
function leftRunning(file: string, name: string): boolean {
  const pid = Number(readFileSync(file, "utf8").trim());
  const cmdline = `/proc/${pid}/cmdline`;
  const alive = existsSync(cmdline) && readFileSync(cmdline, "utf8").split("\0")[0] === name;
  if (alive) process.kill(pid, "SIGKILL");
  return alive;
}

for (const step of ["head-build", "base-build"] as const) {
  test(`a ${step} whose go build stalls is stopped at the build bound, as 124, with nothing of it left`, () => {
    const work = scratch(`${step}-stalls`);
    const name = `stalled-go-${step}`;
    const result = run(work, stubs(work, stallingGo(work, name)), buildAt(step, 2));
    expect(leftRunning(join(work, "go.pid"), name)).toBe(false);
    expect(result.out).toContain("bound: 900");
    expect(result.out).toContain(`${step}=124`);
    expect(result.out).toContain("returned 124");
    expect(result.log(step)).toContain(
      `${step} did not end within its bound of 2 s, so it was stopped`
    );
    expect(result.seconds).toBeLessThan(30);
  });
}

test("a head-build that ends inside the bound passes, and the bound says nothing", () => {
  const work = scratch("head-build-ends");
  const stub = stubs(work, {
    go: 'while [ $# -gt 0 ]; do if [ "$1" = -o ]; then : > "$2"; exit 0; fi; shift; done; exit 1',
  });
  const result = run(work, stub, buildAt("head-build", 30));
  expect(result.out).toContain("head-build=0");
  expect(result.out).toContain("returned 0");
  expect(result.log("head-build")).not.toContain("did not end within");
  expect(existsSync(join(work, "head-build", "envoy-dispatch"))).toBe(true);
});

test("a base-build that ends inside the bound passes, and the bound says nothing", () => {
  const work = scratch("base-build-ends");
  const result = run(work, stubs(work, { go: "exit 0" }), buildAt("base-build", 30));
  expect(result.out).toContain("base-build=0");
  expect(result.out).toContain("returned 0");
  expect(result.log("base-build")).not.toContain("did not end within");
  expect(readFileSync(join(work, "out", "base-build-commit"), "utf8").trim()).toBe("b".repeat(40));
});

/** A bun whose installs print and exit as `answers` says, one a call, counted in <work>/bun-calls. */
function bunAnswering(work: string, answers: { out: string; code: number }[]): string {
  const cases = answers
    .map(({ out, code }, i) => `  ${i + 1}) printf '%b\\n' ${JSON.stringify(out)}; exit ${code} ;;`)
    .join("\n");
  return stubs(work, {
    bun: `n=$(( $(cat ${work}/bun-calls 2> /dev/null || echo 0) + 1 )); echo "$n" > ${work}/bun-calls\ncase "$n" in\n${cases}\n  *) echo "no answer for call $n"; exit 99 ;;\nesac`,
  });
}
const timedOut = {
  out: 'prebuild-install warn install Request timed out\ngyp ERR! stack Error: not found: make\nerror: install script from "better-sqlite3" exited with 1',
  code: 1,
};
const installed = { out: "1 package installed", code: 0 };
const bunCalls = (work: string) => Number(readFileSync(join(work, "bun-calls"), "utf8").trim());

test("an install whose prebuilt download timed out runs once more, and the log keeps both", () => {
  const work = scratch("install-retried");
  const result = run(work, bunAnswering(work, [timedOut, installed]), install);
  expect(result.out).toContain("install=0");
  expect(bunCalls(work)).toBe(2);
  const log = result.log("install");
  expect(log).toContain("prebuild-install warn install Request timed out");
  expect(log).toContain(
    "== the install failed after a prebuilt download timed out, so it runs once more"
  );
  expect(log).toContain("1 package installed");
});

test("an install that times out twice fails after its one retry", () => {
  const work = scratch("install-twice");
  const result = run(work, bunAnswering(work, [timedOut, timedOut]), install);
  expect(result.out).toContain("install=1");
  expect(bunCalls(work)).toBe(2);
});

test("an install that fails for another cause is not run again", () => {
  const work = scratch("install-other");
  const result = run(
    work,
    bunAnswering(work, [
      { out: "error: lockfile had changes, but lockfile is frozen", code: 1 },
      installed,
    ]),
    install
  );
  expect(result.out).toContain("install=1");
  expect(bunCalls(work)).toBe(1);
  expect(result.log("install")).not.toContain("runs once more");
});

test("an install that succeeds runs once", () => {
  const work = scratch("install-once");
  const result = run(work, bunAnswering(work, [installed, installed]), install);
  expect(result.out).toContain("install=0");
  expect(bunCalls(work)).toBe(1);
  expect(result.log("install")).not.toContain("runs once more");
});
