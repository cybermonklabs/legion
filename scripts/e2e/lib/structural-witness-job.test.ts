import { expect } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";

rowWaits(libRowBoundMs);

// bun, bunx and python3: the prelude's dispatch_driver_isolate_work links each from PATH, and
// refuses where one is missing.
const programs = ["bash", "tar", "gzip", "sleep", "timeout", "jq", "awk", "bun", "bunx", "python3"];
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
  const libraries = between(driver, "\njob_libraries=(", ")\n")
    .split(/\s+/)
    .filter(Boolean)
    .map((path) => readFileSync(join(repoRoot, path), "utf8"));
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

/** The driver from its reading of the Jobs' results to its exit: every function and step that judges
 *  a run once each Job's results are under <out>/jobs/<part>. */
const verdictTail = (() => {
  const start = driver.indexOf("# structural_witness_report_of <file>:");
  if (start === -1) throw new Error(`${driverPath} holds no structural_witness_report_of`);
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
 *  rows its report holds, each passed. */
interface Shard {
  side: Side;
  processes: 1 | 2;
  shard: number;
  shards: number;
  listed: readonly string[];
  given: readonly string[];
  ran: readonly string[];
  late?: boolean;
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
  };
}

const partOf = (shard: Shard) => `${shard.side}-${shard.processes}-${shard.shard}`;

/** A Playwright JSON report, or a `--list` listing, of `titles` in one anonymous describe, each test
 *  of `status`. */
function report(titles: readonly string[], status: "expected" | "skipped") {
  return {
    suites: [
      {
        title: "concurrent-witness.e2e.ts",
        specs: [],
        suites: [
          {
            title: "",
            specs: titles.map((title) => ({
              title,
              tests: [{ expectedStatus: "passed", status }],
            })),
          },
        ],
      },
    ],
    errors: [],
    stats: {
      expected: status === "expected" ? titles.length : 0,
      skipped: status === "skipped" ? titles.length : 0,
      unexpected: 0,
      flaky: 0,
    },
  };
}

/** The results of one Job under <out>/jobs/<part>, as its upload unpacks there. */
function writeJob(out: string, shard: Shard): void {
  const dir = join(out, "jobs", partOf(shard));
  mkdirSync(join(dir, "results", "collect"), { recursive: true });
  const write = (file: string, text: string) => writeFileSync(join(dir, file), text);
  const json = (file: string, value: unknown) => write(file, JSON.stringify(value));
  const steps = [
    "postgres",
    "checkout",
    "install",
    ...(shard.side === "base" ? ["base-objects", "base-build"] : ["head-build"]),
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
  json(
    "controls-report.json",
    report(["witness control:observer", "witness control:store-gate"], "expected")
  );
  if (shard.late) return;
  json("collect-report.json", report(shard.ran, "expected"));
  write(join("results", "collect", "witness-row.json"), "{}");
}

/** A shell single-quoted word of `text`. */
const quoted = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;

/** The driver's judging of a run of `shards`, with `grep` where the run had --grep and `answer` as
 *  what compare-controls.ts prints for each process count. */
function judge(
  work: string,
  shards: readonly Shard[],
  options: { grep?: string; answer?: Answer }
): Verdict {
  const out = join(work, "out");
  for (const shard of shards) writeJob(out, shard);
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
    `declare -A job_name=${assoc((shard) => `structural-witness-${partOf(shard)}`)}`,
    `declare -A part_outcome=${assoc(() => "Failed:BackoffLimitExceeded")}`,
    filesOf,
  ].join("\n");
  const result = Bun.spawnSync(["bash", "-c", `${prelude}\n${verdictTail}`], {
    env: { PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`, HOME: work },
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
