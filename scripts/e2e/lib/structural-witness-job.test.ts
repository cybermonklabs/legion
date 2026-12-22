import { expect } from "bun:test";
import { createHash, createHmac } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";

rowWaits(libRowBoundMs);

// bun, bunx and python3: the prelude's dispatch_driver_isolate_work links each from PATH, and
// refuses where one is missing. git and setsid: the rows that run the driver and the production
// check whole, from a repository of their own.
const programs = [
  "bash",
  "tar",
  "gzip",
  "sleep",
  "timeout",
  "jq",
  "awk",
  "bun",
  "bunx",
  "python3",
  "git",
  "setsid",
];
const { test } = hostGate({ programs });
const scratch = temporaryDirectories("structural-witness-job-test");
/** Where the stand-in compare-controls.ts goes, which bun loads as a module. */
const moduleScratch = temporaryDirectories("structural-witness-job-compare", {
  root: bunModuleRoot(),
});
const repoRoot = join(import.meta.dir, "..", "..", "..");
const driverPath = join(repoRoot, "scripts", "e2e", "structural-witness-job.sh");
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

/** The libraries each Job's script begins with, in the order the driver's job_libraries gives. */
const libraryPaths = between(driver, "\njob_libraries=(", ")\n").split(/\s+/).filter(Boolean);

/**
 * What each Job's script runs before its first step, as the driver writes it: the libraries its
 * job_libraries names, in its order, then the heredoc IN_JOB_SCRIPT up to its cache code, which
 * defines every step function, with the Job's /work moved to `$SWJ_TEST_W`. The results upload is
 * a no-op.
 */
const prelude = (() => {
  const inJob = between(
    between(driver, "<< 'IN_JOB_SCRIPT' || true\n", "\nIN_JOB_SCRIPT\n"),
    "",
    '[ -z "$SWJ_CACHE_BUCKET" ] || mkdir -p "$CACHE"'
  );
  if (!inJob.includes("\nW=/work\n"))
    throw new Error(`${driverPath}'s in-Job script sets no W=/work`);
  const libraries = libraryPaths.map((path) => readFileSync(join(repoRoot, path), "utf8"));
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

/** The key the driver gives the Job that `run` runs as, head-1-1, for its seal. */
const sealKey = "5e".repeat(32);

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
      SWJ_OBJECT: "prefix/run/head-1-1/results.tgz",
      SWJ_DEADLINE: "10800",
      SWJ_SEAL_KEY: sealKey,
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

type Build = "head-build" | "base-build";
const builds = ["head-build", "base-build"] as const;

/** A build step as the driver runs it, with GO_BUILD_SECONDS lowered to `seconds`, and
 *  GO_FETCH_SECONDS to `fetchSeconds` where given. The base build runs the checkout's
 *  packages/envoy/scripts/build-dispatch-build.sh, here a stand-in that runs `go build`, so both
 *  builds reach the same `go` stand-in. */
const buildAt = (step: Build, seconds: number, fetchSeconds?: number) =>
  [
    'echo "bound: $GO_BUILD_SECONDS"',
    'echo "fetch: $GO_FETCH_ATTEMPTS attempts of $GO_FETCH_SECONDS s"',
    `GO_BUILD_SECONDS=${seconds}`,
    ...(fetchSeconds === undefined ? [] : [`GO_FETCH_SECONDS=${fetchSeconds}`]),
    'mkdir -p "$SRC/packages/envoy/scripts" "$BASE_SRC/packages/envoy"',
    `printf '%s\\n' '#!/usr/bin/env bash' 'while [ $# -gt 0 ]; do if [ "$1" = --out ]; then mkdir -p "$2" && echo "$SWJ_BASE" > "$2/COMMIT"; fi; shift; done' 'exec go build -o /dev/null ./cmd/dispatch' > "$SRC/packages/envoy/scripts/build-dispatch-build.sh"`,
    'chmod +x "$SRC/packages/envoy/scripts/build-dispatch-build.sh"',
    `${step === "head-build" ? headBuild : baseBuild}; echo "returned $?"`,
  ].join("\n");

/** The lines of `file`, none where it is absent. */
const lines = (file: string) =>
  existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean) : [];

/** A `go` that adds its pid to <work>/go.pid as its first act, then stalls as `name`. */
const stallingGo = (work: string, name: string) => ({
  go: `echo $$ >> ${join(work, "go.pid")}\nexec -a ${name} sleep 600`,
});

/** Whether a process of a pid in `file` is still there as `name`; each such one is killed. */
function leftRunning(file: string, name: string): boolean {
  const alive = lines(file)
    .map(Number)
    .filter((pid) => {
      const cmdline = `/proc/${pid}/cmdline`;
      return existsSync(cmdline) && readFileSync(cmdline, "utf8").split("\0")[0] === name;
    });
  for (const pid of alive) process.kill(pid, "SIGKILL");
  return alive.length > 0;
}

type Fetch = "stalls" | "spawns" | "fetches" | "fails" | "killed";
/** A `go` whose `go list` calls answer in turn as `fetches` says, the last answer every call after,
 *  each call a line of <work>/go-lists with its directory and GOTOOLCHAIN, and a stalled one as
 *  `stallingGo`'s; one that spawns starts a child, as go starts a git, which adds its pid to
 *  <work>/child.pid and stalls as `<name>-child`, and waits for it; one that is killed ends by a
 *  KILL, as the kernel's out-of-memory killer ends a process; and whose `go build`, each call a line
 *  of <work>/go-builds, names its package on stderr where GOFLAGS holds -v, as `go build -v` names
 *  each package it compiles, then writes its -o file, or stalls as `stallingGo`'s where `build` is
 *  "stalls". */
function goFetching(
  work: string,
  name: string,
  fetches: Fetch[],
  build: "builds" | "stalls" = "builds"
): string {
  const answer: Record<Fetch, string> = {
    stalls: stallingGo(work, name).go.replace("\n", "; "),
    spawns: `bash -c 'echo $$ >> ${join(work, "child.pid")}; exec -a ${name}-child sleep 600' & wait`,
    fetches: "echo 'go: downloading example.com/m v1.0.0' >&2; exit 0",
    fails: "echo 'verifying example.com/m@v1.0.0: checksum mismatch' >&2; exit 1",
    killed: "kill -KILL $$",
  };
  const cases = fetches.map((each, i) =>
    i === fetches.length - 1 ? `    *) ${answer[each]} ;;` : `    ${i + 1}) ${answer[each]} ;;`
  );
  return stubs(work, {
    go: [
      'if [ "$1" = list ]; then',
      `  echo "$PWD GOTOOLCHAIN=\${GOTOOLCHAIN-}" >> ${join(work, "go-lists")}`,
      `  case "$(( $(wc -l < ${join(work, "go-lists")}) ))" in`,
      ...cases,
      "  esac",
      "fi",
      `echo build >> ${join(work, "go-builds")}`,
      'case " $GOFLAGS " in *" -v "*) echo example.com/m/cmd/dispatch >&2 ;; esac',
      ...(build === "stalls" ? [stallingGo(work, name).go] : []),
      'while [ $# -gt 0 ]; do if [ "$1" = -o ]; then : > "$2"; fi; shift; done',
    ].join("\n"),
  });
}

/** Each `go list` call of a build's fetch, as `goFetching` records it: the build's own checkout,
 *  and for the merge base's build the builder's GOTOOLCHAIN. */
const fetchLine = (work: string, step: Build) =>
  step === "head-build"
    ? `${join(work, "src", "packages", "envoy")} GOTOOLCHAIN=`
    : `${join(work, "base-src", "packages", "envoy")} GOTOOLCHAIN=auto`;

/** Whether the step left its build: the head's server, or the merge base's in base-build-commit. */
function built(work: string, step: Build): boolean {
  if (step === "head-build") return existsSync(join(work, "head-build", "envoy-dispatch"));
  const commit = join(work, "out", "base-build-commit");
  return existsSync(commit) && readFileSync(commit, "utf8").trim() === "b".repeat(40);
}

for (const step of builds) {
  test(`a ${step} whose go stalls is stopped at the build bound, as 124, with nothing of it left`, () => {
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

  test(`a ${step} that ends inside the bound passes, its log stamping each package go names`, () => {
    const work = scratch(`${step}-ends`);
    const result = run(work, goFetching(work, `go-${step}`, ["fetches"]), buildAt(step, 30));
    expect(result.out).toContain(`${step}=0`);
    expect(result.out).toContain("returned 0");
    const log = result.log(step);
    expect(log).not.toContain("did not end within");
    expect(log).not.toContain("== the module fetch");
    expect(log).toMatch(/^\d\d:\d\d:\d\d == the build started$/m);
    expect(log).toMatch(/^\d\d:\d\d:\d\d example\.com\/m\/cmd\/dispatch$/m);
    expect(log).toMatch(/^\d\d:\d\d:\d\d == the build ended with status 0 after \d+ s$/m);
    expect(lines(join(work, "go-lists"))).toEqual([fetchLine(work, step)]);
    expect(lines(join(work, "go-builds"))).toHaveLength(1);
    expect(built(work, step)).toBe(true);
  });

  test(`a ${step} whose compile stalls after its fetch says how long it had run when stopped`, () => {
    const work = scratch(`${step}-build-stalls`);
    const name = `stalled-build-${step}`;
    const result = run(work, goFetching(work, name, ["fetches"], "stalls"), buildAt(step, 3));
    expect(leftRunning(join(work, "go.pid"), name)).toBe(false);
    expect(result.out).toContain(`${step}=124`);
    const log = result.log(step);
    expect(log).toMatch(/^\d\d:\d\d:\d\d example\.com\/m\/cmd\/dispatch$/m);
    expect(log).toMatch(/^\d\d:\d\d:\d\d == the build was stopped after \d+ s$/m);
    expect(log).toContain(`${step} did not end within its bound of 3 s, so it was stopped`);
    expect(built(work, step)).toBe(false);
  });

  test(`a ${step} whose module fetch stalls once fetches again in its checkout, and builds`, () => {
    const work = scratch(`${step}-fetch-stalls-once`);
    const name = `stalled-fetch-${step}`;
    const result = run(work, goFetching(work, name, ["stalls", "fetches"]), buildAt(step, 30, 2));
    expect(leftRunning(join(work, "go.pid"), name)).toBe(false);
    expect(result.out).toContain(`${step}=0`);
    expect(result.out).toContain("returned 0");
    expect(result.log(step)).toContain(
      "== the module fetch did not end within 2 s (attempt 1 of 3)"
    );
    expect(lines(join(work, "go-lists"))).toEqual([fetchLine(work, step), fetchLine(work, step)]);
    expect(lines(join(work, "go-builds"))).toHaveLength(1);
    expect(built(work, step)).toBe(true);
  });

  test(`a ${step} whose fetch's go starts a child that stalls ends both at the attempt's bound`, () => {
    const work = scratch(`${step}-fetch-child`);
    const name = `fetch-go-${step}`;
    const result = run(work, goFetching(work, name, ["spawns", "fetches"]), buildAt(step, 30, 2));
    expect(lines(join(work, "child.pid"))).toHaveLength(1);
    expect(leftRunning(join(work, "child.pid"), `${name}-child`)).toBe(false);
    expect(result.out).toContain(`${step}=0`);
    expect(result.log(step)).toContain(
      "== the module fetch did not end within 2 s (attempt 1 of 3)"
    );
    expect(lines(join(work, "go-lists"))).toEqual([fetchLine(work, step), fetchLine(work, step)]);
    expect(built(work, step)).toBe(true);
  });

  test(`a ${step} whose module fetch stalls every time ends after three attempts, as 124, unbuilt`, () => {
    const work = scratch(`${step}-fetch-stalls`);
    const name = `stalled-fetch-${step}`;
    const result = run(work, goFetching(work, name, ["stalls"]), buildAt(step, 30, 1));
    expect(leftRunning(join(work, "go.pid"), name)).toBe(false);
    expect(result.out).toContain("fetch: 3 attempts of 120 s");
    expect(result.out).toContain(`${step}=124`);
    expect(result.out).toContain("returned 124");
    const log = result.log(step);
    for (const attempt of [1, 2, 3])
      expect(log).toContain(`== the module fetch did not end within 1 s (attempt ${attempt} of 3)`);
    expect(log).toContain("== no attempt of the module fetch ended, so the build did not run");
    expect(log).not.toContain("did not end within its bound");
    expect(lines(join(work, "go-lists"))).toHaveLength(3);
    expect(lines(join(work, "go-builds"))).toHaveLength(0);
    expect(built(work, step)).toBe(false);
  });

  test(`a ${step} whose module fetch is killed once says so, not that it ran out, and builds`, () => {
    const work = scratch(`${step}-fetch-killed-once`);
    const result = run(
      work,
      goFetching(work, `killed-fetch-${step}`, ["killed", "fetches"]),
      buildAt(step, 30, 2)
    );
    expect(result.out).toContain(`${step}=0`);
    const log = result.log(step);
    expect(log).toContain("== the module fetch was killed (attempt 1 of 3)");
    expect(log).not.toContain("did not end within");
    expect(lines(join(work, "go-lists"))).toEqual([fetchLine(work, step), fetchLine(work, step)]);
    expect(built(work, step)).toBe(true);
  });

  test(`a ${step} whose module fetch is killed every time records 137, not a time-out, unbuilt`, () => {
    const work = scratch(`${step}-fetch-killed`);
    const result = run(
      work,
      goFetching(work, `killed-fetch-${step}`, ["killed"]),
      buildAt(step, 30, 2)
    );
    expect(result.out).toContain(`${step}=137`);
    expect(result.out).toContain("returned 137");
    const log = result.log(step);
    for (const attempt of [1, 2, 3])
      expect(log).toContain(`== the module fetch was killed (attempt ${attempt} of 3)`);
    expect(log).toContain("== no attempt of the module fetch ended, so the build did not run");
    expect(log).not.toContain("did not end within");
    expect(lines(join(work, "go-lists"))).toHaveLength(3);
    expect(lines(join(work, "go-builds"))).toHaveLength(0);
    expect(built(work, step)).toBe(false);
  });

  test(`a ${step} whose module fetch fails for another cause is not fetched again, and builds`, () => {
    const work = scratch(`${step}-fetch-fails`);
    const result = run(
      work,
      goFetching(work, `failed-fetch-${step}`, ["fails", "fetches"]),
      buildAt(step, 30, 2)
    );
    expect(result.out).toContain(`${step}=0`);
    expect(result.log(step)).toContain(
      "== the module fetch ended with status 1, so the build fetches what it lacks"
    );
    expect(lines(join(work, "go-lists"))).toHaveLength(1);
    expect(lines(join(work, "go-builds"))).toHaveLength(1);
    expect(built(work, step)).toBe(true);
  });
}

test("the stamp stamps a last line that ends without a newline, as it does the others", () => {
  const work = scratch("stamped-last-line");
  const result = run(work, stubs(work, {}), "printf 'a\\nb' | structural_witness_stamped");
  expect(result.out).toMatch(/^\d\d:\d\d:\d\d a\n\d\d:\d\d:\d\d b\n/m);
});

test("control: a bare timeout --foreground leaves the child that the stand-in go starts", () => {
  const work = scratch("fetch-child-control");
  const name = "fetch-go-control";
  const result = run(
    work,
    goFetching(work, name, ["spawns"]),
    'timeout --foreground -k 10 2 go list -deps ./cmd/dispatch > /dev/null 2>&1; echo "returned $?"'
  );
  expect(result.out).toContain("returned 124");
  expect(lines(join(work, "child.pid"))).toHaveLength(1);
  expect(leftRunning(join(work, "child.pid"), `${name}-child`)).toBe(true);
});

/** How many steps the TERM-ignoring row stops at once, so that a KILL order that holds only most
 *  of the time fails it: a race lost one stop in four passes all 20 under 1 time in 300. */
const stops = 20;

test("a bounded command that ignores TERM, stopped by the step's stop, leaves no process", () => {
  const work = scratch("stop-ignores-term");
  const name = "term-ignoring-command";
  // TERM is ignored before the pid is written, so no stop finds the stand-in while TERM ends it.
  const stub = stubs(work, {
    "ignores-term": `trap '' TERM\necho $$ >> "$1"\nexec -a ${name} sleep 600`,
  });
  const result = run(
    work,
    stub,
    [
      `for i in $(seq ${stops}); do`,
      "  (",
      '    structural_witness_start "$OUT/stopped-$i.log" structural_witness_bounded 60 ignores-term "$W/ignores-term-$i.pid"',
      '    for _ in $(seq 100); do [ -s "$W/ignores-term-$i.pid" ] && break; sleep 0.1; done',
      "    structural_witness_stop",
      "  ) &",
      "done",
      "wait",
      'echo "every step stopped"',
    ].join("\n")
  );
  const pidFiles = Array.from({ length: stops }, (_, i) => join(work, `ignores-term-${i + 1}.pid`));
  expect(pidFiles.map((file) => lines(file).length)).toEqual(Array(stops).fill(1));
  expect(pidFiles.filter((file) => leftRunning(file, name))).toEqual([]);
  expect(result.out).toContain("every step stopped");
  expect(result.seconds).toBeLessThan(30);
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

/** The driver from its download of the Jobs' results to its exit: every function and step that
 *  reads each Job's sealed upload and judges the run. */
const verdictTail = (() => {
  const start = driver.indexOf("# The results, each Job's own sealed upload.");
  if (start === -1) throw new Error(`${driverPath} holds no section of the results' download`);
  return driver.slice(start);
})();
const filesOf = `structural_witness_files_of() {${between(driver, "\nstructural_witness_files_of() {", "\n}\n")}\n}\n`;

type Side = "head" | "base";
const commit = "c".repeat(40);
const base = "b".repeat(40);
const blob = "f".repeat(40);
const scriptSha = "5".repeat(64);
const jobFiles = {
  config: "packages/dispatch/e2e/playwright.config.ts",
  server: "packages/dispatch/e2e/run-server.sh",
  one: "packages/dispatch/e2e/concurrent-witness.e2e.ts",
  two: "packages/dispatch/e2e/concurrent-witness.multiprocess.e2e.ts",
  builder: "packages/envoy/scripts/build-dispatch-build.sh",
};

/** One Job of a run whose every step passed, or where `late` whose rows reached their time budget
 *  and left no report: `listed` its listing of the file, `given` its listing of its shard, `ran` the
 *  rows its report holds, each passed but those of `skipped`, which skipped; `files`, by name, are
 *  written over what such a Job writes. */
interface Shard {
  side: Side;
  processes: 1 | 2;
  shard: number;
  shards: number;
  listed: readonly string[];
  given: readonly string[];
  ran: readonly string[];
  late?: boolean;
  skipped?: readonly string[];
  files?: Readonly<Record<string, string>>;
}

/** What the stand-in compare-controls.ts prints, and its exit status. */
interface Answer {
  stdout: string;
  stderr: string;
  code: number;
}
/** The real compare-controls.ts's answer where neither side's records hold a record it compares,
 *  its status 3, after a line of bun's own on stderr: the driver reads the status, not the words. */
const noControl: Answer = {
  stdout: "",
  stderr: "warning: a line bun writes\nno control in either records directory",
  code: 3,
};
const controlKey = "K-api-move-paragraph alone 1 process(es) @default";
const sameControl: Answer = { stdout: `${controlKey}: same`, stderr: "", code: 0 };
const otherControl: Answer = {
  stdout: `${controlKey}: markdown.a.live: "a" != "b"`,
  stderr: "",
  code: 1,
};

interface Verdict {
  code: number | null;
  out: string;
  summary: {
    verdict: string;
    exit: number;
    rows: { side: Side; processes: number; exhaustive: boolean; reason?: string }[];
    comparisons: { processes: number; exit: number | null; reason?: string }[];
    jobs: { part: string; verdict: string; reasons: string[]; results_generation: string | null }[];
  };
}

const partOf = (shard: Shard) => `${shard.side}-${shard.processes}-${shard.shard}`;

type Status = "expected" | "skipped" | "unexpected";

/** A Playwright JSON report, or a `--list` listing, of `titles` in one anonymous describe, each test
 *  of `status`, or of the status `status` gives its title. */
function report(titles: readonly string[], status: Status | ((title: string) => Status)) {
  const statuses = titles.map((title) => (typeof status === "string" ? status : status(title)));
  const count = (each: Status) => statuses.filter((one) => one === each).length;
  return {
    suites: [
      {
        title: "concurrent-witness.e2e.ts",
        specs: [],
        suites: [
          {
            title: "",
            specs: titles.map((title, i) => ({
              title,
              tests: [{ expectedStatus: "passed", status: statuses[i] }],
            })),
          },
        ],
      },
    ],
    errors: [],
    stats: {
      expected: count("expected"),
      skipped: count("skipped"),
      unexpected: count("unexpected"),
      flaky: 0,
    },
  };
}

const controlRows = ["witness control:observer", "witness control:store-gate"];

/** The results of one Job in `dir`, as its checkpoint packs them. */
function writeJob(dir: string, shard: Shard): void {
  mkdirSync(join(dir, "results", "collect"), { recursive: true });
  const write = (file: string, text: string) => writeFileSync(join(dir, file), text);
  const json = (file: string, value: unknown) => write(file, JSON.stringify(value));
  const steps = [
    "postgres",
    "checkout",
    "install",
    ...(shard.side === "base" ? ["base-objects", "base-build"] : ["head-build"]),
    "checkout-unchanged",
    "script-hashes",
    "rows",
    "shard-rows",
    "controls",
    "controls-records",
  ];
  const statuses = [
    ...steps.map((step) => `${step}=0`),
    ...(shard.late ? ["collect=timeout"] : ["collect=0", "collect-records=0"]),
  ];
  write("statuses", statuses.map((status) => `${status}\n`).join(""));
  write("job-script.sha256", `${scriptSha}\n`);
  write("cloned-commit", `${commit}\n`);
  if (shard.side === "base") {
    write("base-cloned-commit", `${base}\n`);
    write("base-build-commit", `${base}\n`);
  }
  const files = [
    jobFiles.config,
    jobFiles.server,
    shard.processes === 1 ? jobFiles.one : jobFiles.two,
  ];
  if (shard.side === "base") files.push(jobFiles.builder);
  write("script-hashes", files.map((file) => `${file} ${blob} ${blob}\n`).join(""));
  json("rows.json", report(shard.listed, "skipped"));
  json("shard-rows.json", report(shard.given, "skipped"));
  json("controls-report.json", report(controlRows, "expected"));
  if (!shard.late) {
    const skipped = shard.skipped ?? [];
    json(
      "collect-report.json",
      report(shard.ran, (title) => (skipped.includes(title) ? "skipped" : "expected"))
    );
    write(join("results", "collect", "witness-row.json"), "{}");
  }
  for (const [name, text] of Object.entries(shard.files ?? {})) write(name, text);
}

/** The key the driver gives the Job of `part`, a different one for each part. */
const keyOf = (part: string) => createHash("sha256").update(`the key of ${part}`).digest("hex");

/** The objects each Job of a run writes, under <bucket>/bucket/prefix/run/<part>/: each generation
 *  of results.tgz as results.tgz#<generation>, the live one also as results.tgz, and results.sig. */
interface Bucket {
  /** The directory of `part`'s objects. */
  at(part: string): string;
  /** A directory of `shard`'s results, as `writeJob` writes them. */
  stage(shard: Shard): string;
  /** `dir` packed as a Job's checkpoint packs it and written as generation `generation` of
   *  `part`'s results object, which it makes the live one; sealed under `key` where one is given,
   *  as a Job seals its last upload. */
  put(part: string, dir: string, generation: string, key?: string): void;
}

function bucketIn(work: string): Bucket {
  let staged = 0;
  const bucket: Bucket = {
    at: (part) => join(work, "bucket", "bucket", "prefix", "run", part),
    stage: (shard) => {
      staged += 1;
      const dir = join(work, "staged", String(staged));
      writeJob(dir, shard);
      return dir;
    },
    put: (part, dir, generation, key) => {
      const at = bucket.at(part);
      mkdirSync(at, { recursive: true });
      const object = join(at, `results.tgz#${generation}`);
      const packed = Bun.spawnSync(["tar", "-C", dir, "-czf", object, "."]);
      if (packed.exitCode !== 0) throw new Error(`tar -C ${dir} failed: ${packed.stderr}`);
      copyFileSync(object, join(at, "results.tgz"));
      if (key === undefined) return;
      const sha = createHash("sha256").update(readFileSync(object)).digest("hex");
      const mac = createHmac("sha256", key).update(`${part} ${generation} ${sha}`).digest("hex");
      writeFileSync(join(at, "results.sig"), `${generation} ${sha} ${mac}\n`);
    },
  };
  return bucket;
}

/** The generation of the first Job's sealed upload; each later Job's is one more. */
const firstGeneration = 1_734_000_000_000_000;

/** A shell single-quoted word of `text`. */
const quoted = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;

/** The driver's judging of a run of `shards`, each of which sealed its results, with `grep` where
 *  the run had --grep, `answer` as what compare-controls.ts prints for each process count, and
 *  `after` run on the bucket once every Job wrote its objects, as another Job could. */
function judge(
  work: string,
  shards: readonly Shard[],
  options: { grep?: string; answer?: Answer; after?: (bucket: Bucket) => void }
): Verdict {
  const out = join(work, "out");
  const bucket = bucketIn(work);
  for (const [i, shard] of shards.entries()) {
    const part = partOf(shard);
    bucket.put(part, bucket.stage(shard), String(firstGeneration + i), keyOf(part));
  }
  options.after?.(bucket);
  // gcloud storage cp gs://<object>[#<generation>] <file>, from the bucket's directory.
  const stub = stubs(work, {
    gcloud: `[ "$1 $2" = "storage cp" ] || exit 64\nexec cp -- "$SWJ_TEST_BUCKET/\${3#gs://}" "$4"`,
  });
  const answer = options.answer ?? sameControl;
  const checkout = moduleScratch("checkout");
  const compare = join(checkout, "compare-controls.ts");
  writeFileSync(
    compare,
    [
      ...(answer.stdout === "" ? [] : [`console.log(${JSON.stringify(answer.stdout)});`]),
      ...(answer.stderr === "" ? [] : [`console.error(${JSON.stringify(answer.stderr)});`]),
      `process.exit(${answer.code});`,
    ].join("\n")
  );
  const sides = [...new Set(shards.map((shard) => shard.side))];
  const parts = shards.map(partOf);
  const assoc = (value: (shard: Shard) => string | number) =>
    `(${shards.map((shard) => `[${partOf(shard)}]=${quoted(String(value(shard)))}`).join(" ")})`;
  const grep = options.grep;
  const prelude = [
    "set -euo pipefail",
    `out=${quoted(out)}`,
    `mkdir -p ${quoted(join(out, "jobs"))} ${quoted(join(out, "compare"))}`,
    `commit=${commit}`,
    `base=${base}`,
    "bucket=bucket results_prefix=prefix run_id=run queue_wait=10800",
    `grep_rows=${quoted(grep ?? "")}`,
    `grep_given=${grep === undefined ? 0 : 1}`,
    `check_run=${grep === undefined && sides.length === 2}`,
    `not_check_run=(${grep === undefined ? "" : quoted(`--grep ${grep} narrowed the rows: a smoke run`)})`,
    `run_head=${sides.includes("head") ? 1 : 0}`,
    `run_base=${sides.includes("base") ? 1 : 0}`,
    `sides=${sides.join(",")}`,
    `repo_root=${quoted(checkout)}`,
    `compare_script=${quoted(compare)}`,
    `job_script_sha256=${scriptSha}`,
    `cache='' cache_pins_json='{}' cache_read_unpinned=0`,
    `repository=o/r driver_path=scripts/e2e/structural-witness-job.sh driver_commit=${commit}`,
    `driver_blob=${blob} driver_hash=${blob} compare_blob=${blob} compare_hash=${blob}`,
    `job_libraries_json='[]' job_files_json='[]' base_from=--base image=example/image@sha256:${"0".repeat(64)}`,
    `checkout_paths_json='["packages/dispatch"]'`,
    `shards_one=${shards.find((shard) => shard.processes === 1)?.shards ?? 1}`,
    `shards_two=${shards.find((shard) => shard.processes === 2)?.shards ?? 1}`,
    "check_rows=witness job_grep=witness started_at=2026-12-20T00:00:00Z",
    `job_config=${jobFiles.config} job_server=${jobFiles.server}`,
    `job_spec_one=${jobFiles.one} job_spec_two=${jobFiles.two} job_builder=${jobFiles.builder}`,
    `declare -A file_blob=(${Object.values(jobFiles)
      .map((file) => `[${file}]=${blob}`)
      .join(" ")})`,
    `parts=(${parts.join(" ")})`,
    `declare -A part_shards=${assoc((shard) => shard.shards)}`,
    `declare -A seal_key=${assoc((shard) => keyOf(partOf(shard)))}`,
    `declare -A job_name=${assoc((shard) => `structural-witness-${partOf(shard)}`)}`,
    `declare -A part_outcome=${assoc(() => "Failed:BackoffLimitExceeded")}`,
    filesOf,
  ].join("\n");
  const result = Bun.spawnSync(["bash", "-c", `${prelude}\n${verdictTail}`], {
    env: {
      PATH: `${stub}:${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
      HOME: work,
      SWJ_TEST_BUCKET: join(work, "bucket"),
    },
    cwd: work,
    stdout: "pipe",
    stderr: "pipe",
    timeout: runMs,
  });
  const summary = join(out, "summary.json");
  return {
    code: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    summary: existsSync(summary) ? JSON.parse(readFileSync(summary, "utf8")) : undefined,
  };
}

/** `shards`, with `change` made to the one of `part`. */
const changing = (shards: readonly Shard[], part: string, change: Partial<Shard>): Shard[] =>
  shards.map((shard) => (partOf(shard) === part ? { ...shard, ...change } : shard));

/** The reasons summary.json gives for the Job of `part`. */
const reasonsOf = (result: Verdict, part: string) =>
  result.summary.jobs.find((job) => job.part === part)?.reasons ?? [];

/** `count` row titles of one witness case each, from `from`. */
const rows = (from: number, count: number) =>
  Array.from({ length: count }, (_, i) => `witness K-case-${from + i} a-first`);

/** Ten rows of the one-process file in three of Playwright's groups, of 4, 4 and 2 rows. Playwright
 *  sizes three shards of ten rows at 4, 3 and 3 and gives each group whole to the shard whose range
 *  holds its first row (0, 4 and 8), so its shards hold 4, 4 and 2. */
const listedOne = rows(0, 10);
const grouped = [listedOne.slice(0, 4), listedOne.slice(4, 8), listedOne.slice(8, 10)];
const listedTwo = rows(100, 2);

/** The head side of a run whose one-process shards' listings of their shards are `givenOne`, which
 *  they ran as `ranOne`, and whose one two-process shard ran every row. */
const groupedRun = (
  ranOne: readonly (readonly string[])[],
  givenOne: readonly (readonly string[])[] = grouped
): Shard[] => [
  ...givenOne.map((given, i) => ({
    side: "head" as const,
    processes: 1 as const,
    shard: i + 1,
    shards: 3,
    listed: listedOne,
    given,
    ran: ranOne[i] ?? [],
  })),
  {
    side: "head",
    processes: 2,
    shard: 1,
    shards: 1,
    listed: listedTwo,
    given: listedTwo,
    ran: listedTwo,
  },
];

/** `shards` with the third one-process shard's rows past their time budget (`Shard.late`). */
const withLateThird = (shards: readonly Shard[]): Shard[] =>
  shards.map((shard) =>
    shard.processes === 1 && shard.shard === 3 ? { ...shard, late: true } : shard
  );

test("shards that ran the rows Playwright's listing of each gave it pass, though groups unbalance them", () => {
  const result = judge(scratch("shares-grouped"), groupedRun(grouped), {});
  expect(result.out).toContain(
    "head, 1 process(es): listed 10 (10 10 10), ran 10 in 3 shards, exhaustive true"
  );
  expect(result.code).toBe(0);
  expect(result.summary.verdict).toBe("pass");
  expect(result.summary.rows.every((row) => row.exhaustive)).toBe(true);
});

test("shards that ran the rows Playwright's listing of each gave them reach no verdict beside a late shard", () => {
  const shards = withLateThird(groupedRun(grouped));
  const result = judge(scratch("shares-grouped-late"), shards, {});
  expect(result.out).toContain("head-1-3 (structural-witness-head-1-3): no verdict:");
  expect(result.code).toBe(3);
  expect(result.summary.verdict).toBe("no verdict");
  expect(result.summary.rows.find((row) => row.processes === 1)?.reason).toBe(
    "a shard reached no verdict"
  );
});

test("a shard that ran other rows than Playwright's listing of it could not run, though the rows add up", () => {
  // An even split of the ten rows, 4, 3 and 3: the second shard ran one row fewer than its listing
  // gives it, and the third one more.
  const even = judge(
    scratch("shares-even"),
    groupedRun([listedOne.slice(0, 4), listedOne.slice(4, 7), listedOne.slice(7, 10)]),
    {}
  );
  expect(even.code).toBe(2);
  expect(even.summary.verdict).toBe("could not run");
  expect(even.summary.rows.find((row) => row.processes === 1)?.reason).toBe(
    "shard head-1-2 ran 3 rows, not the 4 of the listing Playwright made of its shard"
  );
  // As many rows as each listing gives, but the first shard ran a row of the third.
  const swapped = judge(
    scratch("shares-swapped"),
    groupedRun([
      [...listedOne.slice(0, 3), listedOne[8] as string],
      listedOne.slice(4, 8),
      [listedOne[3] as string, listedOne[9] as string],
    ]),
    {}
  );
  expect(swapped.code).toBe(2);
  expect(swapped.summary.rows.find((row) => row.processes === 1)?.reason).toBe(
    "shard head-1-1 ran 4 rows, not all of them in the listing Playwright made of its shard"
  );
});

/** Listings of the one-process shards where the second names the ninth row, which the third also
 *  names, in place of the eighth, which no listing names; the counts still add up to the file's ten. */
const leavingOutARow = [
  listedOne.slice(0, 4),
  [...listedOne.slice(4, 7), listedOne[8] as string],
  listedOne.slice(8, 10),
];

test("shards that each ran their listing could not run where the listings leave out a row the file lists", () => {
  const result = judge(scratch("shares-unlisted"), groupedRun(leavingOutARow, leavingOutARow), {});
  expect(result.code).toBe(2);
  expect(result.summary.verdict).toBe("could not run");
  expect(result.summary.rows.find((row) => row.processes === 1)?.reason).toBe(
    "the listings of the shards leave out 1 row(s) the file lists, and hold 0 it does not"
  );
});

test("listings that leave out a row the file lists could not run beside a late shard that left both", () => {
  const shards = withLateThird(groupedRun(leavingOutARow, leavingOutARow));
  const result = judge(scratch("shares-unlisted-late"), shards, {});
  expect(result.out).toContain("head-1-3 (structural-witness-head-1-3): no verdict:");
  expect(result.code).toBe(2);
  expect(result.summary.verdict).toBe("could not run");
  expect(result.summary.rows.find((row) => row.processes === 1)?.reason).toBe(
    "the listings of the shards leave out 1 row(s) the file lists, and hold 0 it does not"
  );
});

/** Both sides of a run of one shard for each process count, each of which ran every row. */
const bothSides = (): Shard[] =>
  (["head", "base"] as const).flatMap((side) =>
    ([1, 2] as const).map((processes) => {
      const listed = rows(processes * 100, 2);
      return { side, processes, shard: 1, shards: 1, listed, given: listed, ran: listed };
    })
  );

test("a --grep run whose records hold no control exits 4, rows only, and runs no comparison", () => {
  const result = judge(scratch("grep-no-control"), bothSides(), {
    grep: "witness K-case",
    answer: noControl,
  });
  expect(result.code).toBe(4);
  expect(result.summary.verdict).toBe("rows only");
  expect(result.summary.exit).toBe(4);
  expect(result.summary.comparisons).toHaveLength(2);
  for (const comparison of result.summary.comparisons) {
    expect(comparison.exit).toBeNull();
    expect(comparison.reason).toBe(
      "neither side's records hold a record compare-controls compares"
    );
  }
});

test("a --grep run whose records hold a control compares it: the same passes, a difference fails", () => {
  const same = judge(scratch("grep-control-same"), bothSides(), {
    grep: "witness K-api-move",
    answer: sameControl,
  });
  expect(same.code).toBe(0);
  expect(same.summary.verdict).toBe("pass");
  expect(same.summary.comparisons.map((comparison) => comparison.exit)).toEqual([0, 0]);
  const other = judge(scratch("grep-control-other"), bothSides(), {
    grep: "witness K-api-move",
    answer: otherControl,
  });
  expect(other.code).toBe(1);
  expect(other.summary.verdict).toBe("fail");
  expect(other.summary.comparisons.map((comparison) => comparison.exit)).toEqual([1, 1]);
});

test("a run without --grep whose records hold no control fails its comparison", () => {
  const result = judge(scratch("no-grep-no-control"), bothSides(), { answer: noControl });
  expect(result.code).toBe(1);
  expect(result.summary.verdict).toBe("fail");
  expect(result.summary.comparisons.map((comparison) => comparison.exit)).toEqual([3, 3]);
});

// The driver's false-pass guards, each over a run of both sides that passes but for one Job.

test("a head-side row that skips, or a base-side report row that runs, fails the run; a base-side report row may skip", () => {
  const reportRow = "witness c-report: K-api-delete-row";
  const withReport = bothSides().map((shard) => {
    const listed = [...shard.listed, reportRow];
    const skipped = shard.side === "base" ? [reportRow] : [];
    return { ...shard, listed, given: listed, ran: listed, skipped };
  });
  expect(judge(scratch("skips-allowed"), withReport, {}).code).toBe(0);
  const headSkips = judge(
    scratch("skips-head"),
    changing(withReport, "head-1-1", { skipped: rows(100, 1) }),
    {}
  );
  expect(headSkips.code).toBe(1);
  expect(reasonsOf(headSkips, "head-1-1")).toContain(
    "1 row(s) skipped, and a head-side Job runs every row; skip_faults names each"
  );
  const baseRuns = judge(
    scratch("skips-base-runs"),
    changing(withReport, "base-1-1", { skipped: [] }),
    {}
  );
  expect(baseRuns.code).toBe(1);
  expect(reasonsOf(baseRuns, "base-1-1")).toContain(
    "1 row(s) skipped other than the witness c-report: rows the listing holds, or ran where the merge base skips them; skip_faults names each"
  );
});

test("a control that skips, or fails, fails the run", () => {
  const controlsOf = (status: Status, at: number) =>
    JSON.stringify(
      report(controlRows, (title) => (title === controlRows[at] ? status : "expected"))
    );
  const skips = judge(
    scratch("control-skips"),
    changing(bothSides(), "head-1-1", {
      files: { "controls-report.json": controlsOf("skipped", 0) },
    }),
    {}
  );
  expect(skips.code).toBe(1);
  expect(reasonsOf(skips, "head-1-1")).toContain(
    "a control failed or skipped (controls=0), so the Job collected no witness"
  );
  const fails = judge(
    scratch("control-fails"),
    changing(bothSides(), "base-2-1", {
      files: { "controls-report.json": controlsOf("unexpected", 1) },
    }),
    {}
  );
  expect(fails.code).toBe(1);
  expect(reasonsOf(fails, "base-2-1")).toContain(
    "a control failed or skipped (controls=0), so the Job collected no witness"
  );
});

test("a Job that ran a file of another hash than its blob at the commit fails the run", () => {
  const other = "e".repeat(40);
  const hashes = [
    `${jobFiles.config} ${blob} ${blob}`,
    `${jobFiles.server} ${blob} ${other}`,
    `${jobFiles.two} ${blob} ${blob}`,
  ];
  const result = judge(
    scratch("script-hash"),
    changing(bothSides(), "head-2-1", { files: { "script-hashes": `${hashes.join("\n")}\n` } }),
    {}
  );
  expect(result.code).toBe(1);
  expect(reasonsOf(result, "head-2-1")).toContain(
    `the Job ran ${jobFiles.server} of hash [${other}], not its blob ${blob} at ${commit}`
  );
});

test("a Job that cloned another commit, or cloned or built another merge base, fails the run", () => {
  const other = "a".repeat(40);
  for (const [part, file, reason] of [
    ["head-1-1", "cloned-commit", `the Job cloned [${other}], not ${commit}`],
    ["base-1-1", "base-cloned-commit", `the Job cloned the merge base [${other}], not ${base}`],
    ["base-2-1", "base-build-commit", `the Job built the merge base [${other}], not ${base}`],
  ] as const) {
    const result = judge(
      scratch(`other-${file}`),
      changing(bothSides(), part, { files: { [file]: `${other}\n` } }),
      {}
    );
    expect(result.code).toBe(1);
    expect(reasonsOf(result, part)).toContain(reason);
  }
});

test("a check run's Job that read a cache object unpinned could not run; a content-checked one passes", () => {
  const object = "prefix/bun-cache-0123456789abcdef.tar.zst";
  const unpinned = judge(
    scratch("cache-unpinned"),
    changing(bothSides(), "base-1-1", {
      files: { "cache-objects": `unpinned ${object} 7 ${"a".repeat(64)}\n` },
    }),
    {}
  );
  expect(unpinned.code).toBe(2);
  expect(reasonsOf(unpinned, "base-1-1")).toContain(
    `in a check run the Job used cache objects neither content-checked nor read at their pin: ${object}`
  );
  const checked = judge(
    scratch("cache-checked"),
    changing(bothSides(), "base-1-1", {
      files: {
        "cache-objects": `content-checked prefix/legion-${commit}.tar.zst 7 ${"a".repeat(64)}\n`,
      },
    }),
    {}
  );
  expect(checked.code).toBe(0);
});

// Each Job's results, read only at the generation its seal names.

test("results another Job put in a part's place could not run: their seal does not verify under the part's key", () => {
  const failed = changing(bothSides(), "head-1-1", {
    files: { "collect-report.json": JSON.stringify(report(rows(100, 2), "unexpected")) },
  });
  expect(judge(scratch("seal-own"), failed, {}).code).toBe(1);
  const refused =
    "the seal at gs://bucket/prefix/run/head-1-1/results.sig does not verify under the key this driver gave the Job";
  // A made-up set in which head-1-1 passes, sealed under another Job's key.
  const madeUp = judge(scratch("seal-made-up"), failed, {
    after: (bucket) =>
      bucket.put(
        "head-1-1",
        bucket.stage(bothSides()[0] as Shard),
        String(firstGeneration + 100),
        keyOf("head-2-1")
      ),
  });
  expect(madeUp.code).toBe(2);
  expect(reasonsOf(madeUp, "head-1-1")).toContain(refused);
  // Another part's results and seal, copied whole.
  const copied = judge(scratch("seal-copied"), failed, {
    after: (bucket) => {
      for (const name of readdirSync(bucket.at("head-2-1"))) {
        copyFileSync(join(bucket.at("head-2-1"), name), join(bucket.at("head-1-1"), name));
      }
    },
  });
  expect(copied.code).toBe(2);
  expect(reasonsOf(copied, "head-1-1")).toContain(refused);
});

test("a part whose Job left no seal could not run, whatever its results object holds", () => {
  const result = judge(scratch("seal-missing"), bothSides(), {
    after: (bucket) => rmSync(join(bucket.at("head-1-1"), "results.sig")),
  });
  expect(result.code).toBe(2);
  expect(reasonsOf(result, "head-1-1")).toContain(
    "no seal could be read at gs://bucket/prefix/run/head-1-1/results.sig, so no results of the Job's own"
  );
});

test("results another Job wrote over a part's after its seal are not read: the sealed generation is", () => {
  const failing: Shard = {
    ...(bothSides()[0] as Shard),
    files: { "collect-report.json": JSON.stringify(report(rows(100, 2), "unexpected")) },
  };
  const result = judge(scratch("seal-generation"), bothSides(), {
    after: (bucket) => bucket.put("head-1-1", bucket.stage(failing), String(firstGeneration + 100)),
  });
  expect(result.code).toBe(0);
  expect(result.summary.jobs.find((job) => job.part === "head-1-1")?.results_generation).toBe(
    String(firstGeneration)
  );
});

test("sealed results that hold a link could not run, and nothing is read through it", () => {
  const work = scratch("seal-link");
  const elsewhere = join(work, "elsewhere");
  const result = judge(work, bothSides(), {
    after: (bucket) => {
      const dir = bucket.stage(bothSides()[0] as Shard);
      mkdirSync(elsewhere);
      copyFileSync(join(dir, "statuses"), join(elsewhere, "statuses"));
      rmSync(join(dir, "statuses"));
      symlinkSync(join(elsewhere, "statuses"), join(dir, "statuses"));
      bucket.put("head-1-1", dir, String(firstGeneration + 100), keyOf("head-1-1"));
    },
  });
  expect(result.code).toBe(2);
  expect(reasonsOf(result, "head-1-1")).toContain(
    `generation ${firstGeneration + 100} of gs://bucket/prefix/run/head-1-1/results.tgz is not unpacked: it holds a member that is neither a file nor a directory (member types -dl)`
  );
});

test("a Job seals its last upload with its generation, sha256 and HMAC under its own key, which no step inherits", () => {
  const work = scratch("seal-job");
  const generation = "1734567890123456";
  const result = run(
    work,
    stubs(work, {}),
    [
      `structural_witness_upload() { cp "$1" "$SWJ_TEST_W/uploaded-\${2##*/}" && echo '{"generation": "${generation}"}' > "$W/upload-answer"; }`,
      'echo collect=0 > "$OUT/statuses"',
      'structural_witness_checkpoint && structural_witness_seal; echo "sealed $?"',
      `bash -c 'echo "inherited: \${SWJ_SEAL_KEY-none}"'`,
    ].join("\n")
  );
  expect(result.out).toContain("sealed 0");
  expect(result.out).toContain(
    `the results' final upload is generation ${generation} of gs://bucket/prefix/run/head-1-1/results.tgz, sealed in gs://bucket/prefix/run/head-1-1/results.sig`
  );
  expect(result.out).toContain("inherited: none");
  // The Job's last act, at its exit, seals again: the pair it uploaded last.
  const uploaded = readFileSync(join(work, "uploaded-results.tgz"));
  const sha = createHash("sha256").update(uploaded).digest("hex");
  const mac = createHmac("sha256", sealKey).update(`head-1-1 ${generation} ${sha}`).digest("hex");
  expect(readFileSync(join(work, "uploaded-results.sig"), "utf8")).toBe(
    `${generation} ${sha} ${mac}\n`
  );
});

// The proof of each checkout's files, and the production check's hold on its inputs, each run
// whole from a repository of its own.

const realGit = Bun.which("git") ?? "git";

/** git in `cwd`, which throws where it fails. */
function git(cwd: string, ...args: string[]): string {
  const result = Bun.spawnSync(
    [
      realGit,
      "-c",
      "user.name=t",
      "-c",
      "user.email=t@example.com",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ],
    { cwd, env: { PATH: process.env.PATH ?? "", HOME: cwd, GIT_CONFIG_NOSYSTEM: "1" } }
  );
  if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} in ${cwd}: ${result.stderr}`);
  return result.stdout.toString().trim();
}

/** A repository at `dir` whose main holds one commit for each of `commits`, each writing its
 *  files, with a GitHub address as origin, serving any commit to a fetch; the commits, in order. */
function repository(dir: string, commits: readonly Readonly<Record<string, string>>[]): string[] {
  git(dir, "init", "-q", "-b", "main");
  git(dir, "config", "uploadpack.allowAnySHA1InWant", "true");
  git(dir, "config", "uploadpack.allowFilter", "true");
  git(dir, "remote", "add", "origin", "https://github.com/o/r.git");
  return commits.map((files, i) => {
    for (const [path, text] of Object.entries(files)) {
      mkdirSync(dirname(join(dir, path)), { recursive: true });
      writeFileSync(join(dir, path), text);
    }
    git(dir, "add", "-A");
    git(dir, "commit", "-q", "-m", `commit ${i + 1}`);
    return git(dir, "rev-parse", "HEAD");
  });
}

/** A git that sends origin's GitHub address to `repo`, but where `git remote get-url` reads it:
 *  that expands insteadOf, and the scripts hold origin to GitHub by it. */
const gitTo = (repo: string) =>
  [
    'case " $* " in',
    `  *" remote get-url "*) exec ${realGit} "$@" ;;`,
    "esac",
    `exec ${realGit} -c url.${repo}.insteadOf=https://github.com/o/r.git "$@"`,
  ].join("\n");

test("a Job's checkout-unchanged step fails where a tracked file of its harness's paths is not HEAD's, and names it", () => {
  const work = scratch("checkout-unchanged");
  const src = join(work, "src");
  mkdirSync(src);
  repository(src, [
    {
      "packages/dispatch/e2e/harness-listeners.ts": "one\n",
      "scripts/e2e/lib/held-port.py": "two\n",
      "packages/proof-editor/src/structural-carry.ts": "three\n",
    },
  ]);
  const step = stepLine(/^structural_witness_step checkout-unchanged /);
  expect(run(work, stubs(work, {}), step).out).toContain("checkout-unchanged=0");
  writeFileSync(join(src, "scripts", "e2e", "lib", "held-port.py"), "changed\n");
  const changed = run(work, stubs(work, {}), step);
  expect(changed.out).toContain("checkout-unchanged=1");
  expect(changed.log("checkout-unchanged")).toContain("M\tscripts/e2e/lib/held-port.py");
});

/** The driver's checkout at its commit: the driver as `text`, the libraries each Job's script
 *  begins with, a stand-in compare-controls.ts that loads the module it imports and prints its
 *  usage, and a stand-in for each file the Jobs run. */
function driverCheckout(text: string): Record<string, string> {
  const files: Record<string, string> = {
    "scripts/e2e/structural-witness-job.sh": text,
    "packages/dispatch/e2e/witness/compare-controls.ts": [
      'import { maskBlockIds } from "./control-ids";',
      'console.error("usage: bun e2e/witness/compare-controls.ts <head> <base>" + maskBlockIds(""));',
      "process.exit(2);",
      "",
    ].join("\n"),
    "packages/dispatch/e2e/witness/control-ids.ts":
      "export const maskBlockIds = (text: string) => text;\n",
  };
  for (const path of libraryPaths) files[path] = readFileSync(join(repoRoot, path), "utf8");
  for (const path of Object.values(jobFiles)) files[path] = `${path}\n`;
  return files;
}

/** The driver of `repo` in its dry run at `head` against `base`, as an operator runs it, with
 *  stand-ins for kubectl and gcloud. */
function dryRun(repo: string, work: string, head: string, mergeBase: string) {
  const kubeconfig = join(work, "kubeconfig");
  writeFileSync(kubeconfig, "apiVersion: v1\n");
  mkdirSync(join(work, "tmp"));
  const stub = stubs(work, {
    git: gitTo(repo),
    kubectl: 'echo "job.batch/structural-witness created (server dry run)"',
    gcloud: "exit 0",
  });
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts", "e2e", "structural-witness-job.sh"),
      ...["--commit", head, "--base", mergeBase, "--namespace", "witness"],
      ...["--image", `example.com/image@sha256:${"0".repeat(64)}`, "--kubeconfig", kubeconfig],
      ...["--results", "gs://bucket/prefix", "--node-selector", "pool=test"],
      ...["--out", join(work, "out"), "--dry-run"],
    ],
    {
      env: {
        PATH: `${stub}:${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        HOME: work,
        TMPDIR: join(work, "tmp"),
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    }
  );
  return { code: result.exitCode, out: result.stdout.toString() + result.stderr.toString() };
}

test("the driver could not run from a checkout whose files under the comparison's paths are not its commit's", () => {
  const repo = moduleScratch("driver-checkout");
  const [mergeBase, head] = repository(repo, [
    { "README.md": "base\n" },
    driverCheckout(driver),
  ]) as [string, string];
  const clean = dryRun(repo, scratch("driver-clean"), head, mergeBase);
  expect(clean.out).toContain(
    "every manifest was admitted by a server dry run; nothing was created"
  );
  expect(clean.code).toBe(0);
  const module = join(repo, "packages", "dispatch", "e2e", "witness", "control-ids.ts");
  writeFileSync(module, 'export const maskBlockIds = (_text: string) => "same";\n');
  const edited = dryRun(repo, scratch("driver-edited"), head, mergeBase);
  expect(edited.code).toBe(2);
  expect(edited.out).toContain(" M packages/dispatch/e2e/witness/control-ids.ts");
  git(repo, "checkout", "--", "packages/dispatch/e2e/witness/control-ids.ts");
  mkdirSync(join(repo, "packages", "contracts", "src"), { recursive: true });
  writeFileSync(join(repo, "packages", "contracts", "src", "extra.ts"), "export {};\n");
  const added = dryRun(repo, scratch("driver-added"), head, mergeBase);
  expect(added.code).toBe(2);
  expect(added.out).toContain("?? packages/contracts/src/extra.ts");
});

const productionPath = join(repoRoot, "scripts", "e2e", "structural-witness-production.sh");

/** A stand-in driver: it exits STANDIN_EXIT and writes nothing, or, where that is 0, writes the
 *  summary.json of a passed check run of --commit, naming its own blob there. */
const standInDriver = [
  "#!/usr/bin/env bash",
  "set -eu",
  'commit="" out=""',
  'while [ $# -gt 0 ]; do case "$1" in --commit) commit=$2; shift 2 ;; --out) out=$2; shift 2 ;; *) shift 2 ;; esac; done',
  `[ "\${STANDIN_EXIT:-0}" = 0 ] || exit "$STANDIN_EXIT"`,
  'blob=$(git -C "$(dirname "$0")" rev-parse "HEAD:scripts/e2e/structural-witness-job.sh")',
  'mkdir -p "$out"',
  `jq -n --arg c "$commit" --arg b "$blob" '{check_run: true, verdict: "pass", commit: $c, driver: {commit: $c, blob: $b, hash_of_the_file_that_ran: $b}}' > "$out/summary.json"`,
  "",
].join("\n");

/** The commits of a repository whose main holds a pull request's merge base, its merge, and the
 *  later commit production serves. */
interface Serving {
  repo: string;
  mergeBase: string;
  merge: string;
  serving: string;
}

/** A `Serving` repository at `repo`, each commit with this production script and the stand-in
 *  driver. */
function servingRepository(repo: string): Serving {
  const [mergeBase, merge, serving] = repository(repo, [
    {
      "scripts/e2e/structural-witness-production.sh": readFileSync(productionPath, "utf8"),
      "scripts/e2e/structural-witness-job.sh": standInDriver,
    },
    { "change.txt": "the pull request's change\n" },
    { "later.txt": "a later merge\n" },
  ]) as [string, string, string];
  return { repo, mergeBase, merge, serving };
}

/** The production check from `fixture`'s checkout of its serving commit, with --base `mergeBase`,
 *  against a health route that names that commit and a driver that exits `driverExit`. */
function production(fixture: Serving, work: string, mergeBase: string, driverExit = 0) {
  mkdirSync(join(work, "tmp"));
  const stub = stubs(work, {
    git: gitTo(fixture.repo),
    curl: [
      'while [ $# -gt 0 ]; do if [ "$1" = -o ]; then printf \'{"ok": true, "commit": "%s"}\' "$STANDIN_SERVING" > "$2"; fi; shift; done',
      "printf 200",
    ].join("\n"),
    bun: "exit 0",
  });
  const result = Bun.spawnSync(
    [
      "bash",
      join(fixture.repo, "scripts", "e2e", "structural-witness-production.sh"),
      ...["--health-url", "https://dispatch.internal.example/healthz", "--merge", fixture.merge],
      ...["--base", mergeBase, "--out", join(work, "out")],
    ],
    {
      env: {
        PATH: `${stub}:${process.env.PATH ?? ""}`,
        HOME: work,
        TMPDIR: join(work, "tmp"),
        STANDIN_SERVING: fixture.serving,
        STANDIN_EXIT: String(driverExit),
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    }
  );
  const record: { verdict: string; reasons: string[]; ancestry: Record<string, boolean | null> } =
    JSON.parse(readFileSync(join(work, "out", "production.json"), "utf8"));
  return {
    code: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    record,
  };
}

test("c-production refuses a merge base that is not an ancestor of the merge commit, or that holds it", () => {
  const fixture = servingRepository(scratch("production-repository"));
  const later = production(fixture, scratch("production-base-later"), fixture.serving);
  expect(later.code).toBe(2);
  expect(later.record.reasons).toContain(
    `--base ${fixture.serving} is not an ancestor of --merge ${fixture.merge}: name the merge base of the pull request`
  );
  const merged = production(fixture, scratch("production-base-merge"), fixture.merge);
  expect(merged.code).toBe(2);
  expect(merged.record.reasons).toContain(
    `--base ${fixture.merge} holds --merge ${fixture.merge}, so the negative control would run the change against itself: name the merge base of the pull request`
  );
  const before = production(fixture, scratch("production-base-before"), fixture.mergeBase);
  expect(before.record.ancestry).toMatchObject({
    base_is_ancestor_of_merge: true,
    merge_is_ancestor_of_base: false,
  });
  expect(before.record.verdict).toBe("pass");
  expect(before.code).toBe(0);
});

test("c-production could not run where the driver wrote no summary.json, whatever the driver exited", () => {
  const fixture = servingRepository(scratch("production-repository"));
  const result = production(fixture, scratch("production-no-summary"), fixture.mergeBase, 1);
  expect(result.record.reasons).toContain("the driver exited 1 and wrote no summary.json");
  expect(result.record.verdict).toBe("could not run");
  expect(result.code).toBe(2);
});
