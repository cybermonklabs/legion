import { expect } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const programs = ["bash", "tar", "gzip", "sleep", "timeout"];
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
 *  KILL, as the kernel's out-of-memory killer ends a process; and whose `go build` writes its -o
 *  file, each call a line of <work>/go-builds. */
function goFetching(work: string, name: string, fetches: Fetch[]): string {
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

  test(`a ${step} that ends inside the bound passes, and the bound and the fetch say nothing`, () => {
    const work = scratch(`${step}-ends`);
    const result = run(work, goFetching(work, `go-${step}`, ["fetches"]), buildAt(step, 30));
    expect(result.out).toContain(`${step}=0`);
    expect(result.out).toContain("returned 0");
    expect(result.log(step)).not.toContain("did not end within");
    expect(result.log(step)).not.toContain("== the module fetch");
    expect(lines(join(work, "go-lists"))).toEqual([fetchLine(work, step)]);
    expect(lines(join(work, "go-builds"))).toHaveLength(1);
    expect(built(work, step)).toBe(true);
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
