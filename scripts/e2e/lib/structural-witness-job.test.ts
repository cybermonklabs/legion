import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import {
  type Answer,
  bothSides,
  controlKey,
  driver,
  driverLine,
  git,
  judging,
  programs,
  quoted,
  repository,
  rows,
  run,
  runJobScript,
  type Shard,
  sameControl,
  stepLine,
  stubs,
} from "./structural-witness-job-rig";

rowWaits(libRowBoundMs);

const { test } = hostGate({ programs });
const scratch = temporaryDirectories("structural-witness-job-test");
/** Where the stand-in compare-controls.ts goes, which bun loads as a module. */
const moduleScratch = temporaryDirectories("structural-witness-job-compare", {
  root: bunModuleRoot(),
});
const judge = judging(moduleScratch);

// A step line is found whether or not it is bounded, so a driver whose build lost its bound still
// runs that build here, and its row fails on what the step did rather than on a missing line.
const headBuild = stepLine(/^\s*structural_witness_(bounded_)?step head-build /);
const baseBuild = stepLine(/^\s*structural_witness_(bounded_)?step base-build /);
const install = stepLine(/^structural_witness_step install /);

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

test("a step that rewrites the Job's script in place changes none of the steps after it", () => {
  const work = scratch("job-script-rewrite");
  const postgres = driverLine(/^structural_witness_step postgres /);
  // The script's first date runs before its first step and rewrites that step's line, byte for
  // byte, in /work/job.sh; cp fails the step, and curl the uploads.
  const stub = stubs(work, {
    date: [
      'if [ ! -e "$SWJ_TEST_W/rewrote" ]; then',
      '  : > "$SWJ_TEST_W/rewrote"',
      `  old=${quoted(postgres)}`,
      `  new=${quoted("echo rewritten; exit 7".padEnd(postgres.length, " "))}`,
      '  text=$(< "$SWJ_TEST_W/job.sh")',
      `  printf '%s\\n' "\${text/"$old"/"$new"}" > "$SWJ_TEST_W/job.sh"`,
      "fi",
      "echo 2026-12-20T00:00:00Z",
    ].join("\n"),
    cp: "exit 1",
    curl: "exit 7",
  });
  const result = runJobScript(work, stub);
  expect(readFileSync(join(work, "job.sh"), "utf8")).toContain("echo rewritten; exit 7");
  expect(result.out).not.toContain("rewritten");
  expect(lines(join(work, "out", "statuses"))).toEqual(["postgres=1"]);
  expect(readFileSync(join(work, "out", "exit-status"), "utf8")).toBe("2\n");
});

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

/** The real compare-controls.ts's answer where neither side's records hold a record it compares,
 *  its status 3, after a line of bun's own on stderr: the driver reads the status, not the words. */
const noControl: Answer = {
  stdout: "",
  stderr: "warning: a line bun writes\nno control in either records directory",
  code: 3,
};
const otherControl: Answer = {
  stdout: `${controlKey}: markdown.a.live: "a" != "b"`,
  stderr: "",
  code: 1,
};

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
      "compare-controls compares no record of either side: they hold none it compares, or only rows main cannot produce"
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

/** The real compare-controls.ts's answer where one control is the same on both sides and another
 *  is a row main cannot produce, which it lists as not compared. */
const notProducible: Answer = {
  stdout: `${controlKey}: same\ncontrol:C-programmatic:A-alone: not compared, main cannot produce its step`,
  stderr: "",
  code: 0,
};

test("a comparison counts no row main cannot produce among the lines not the same", () => {
  const result = judge(scratch("not-producible"), bothSides(), { answer: notProducible });
  expect(result.out).toContain("  1 process(es): exit 0, 0 line(s) not same;");
  expect(result.code).toBe(0);
});

test("a run without --grep whose records hold no control fails its comparison", () => {
  const result = judge(scratch("no-grep-no-control"), bothSides(), { answer: noControl });
  expect(result.code).toBe(1);
  expect(result.summary.verdict).toBe("fail");
  expect(result.summary.comparisons.map((comparison) => comparison.exit)).toEqual([3, 3]);
});

// Each Job's checkout-unchanged step, over a repository of its own.

const checkoutStep = stepLine(/^structural_witness_step checkout-unchanged /);

test("a Job's checkout-unchanged step fails where a tracked file of its harness's paths is not the commit's, and names it", () => {
  const work = scratch("checkout-unchanged");
  const src = join(work, "src");
  mkdirSync(src);
  const [head] = repository(src, [
    {
      "packages/dispatch/e2e/harness-listeners.ts": "one\n",
      "scripts/e2e/lib/held-port.py": "two\n",
      "packages/proof-editor/src/structural-carry.ts": "three\n",
    },
  ]) as [string];
  const env = { SWJ_COMMIT: head };
  expect(run(work, stubs(work, {}), checkoutStep, env).out).toContain("checkout-unchanged=0");
  writeFileSync(join(src, "scripts", "e2e", "lib", "held-port.py"), "changed\n");
  const changed = run(work, stubs(work, {}), checkoutStep, env);
  expect(changed.out).toContain("checkout-unchanged=1");
  expect(changed.log("checkout-unchanged")).toContain("M\tscripts/e2e/lib/held-port.py");
});

test("a Job's checkout-unchanged step fails where a tracked file under packages/contracts or packages/test-fixtures is not the commit's", () => {
  const work = scratch("checkout-unchanged-imports");
  const src = join(work, "src");
  mkdirSync(src);
  const imported = ["packages/contracts/src/ids.ts", "packages/test-fixtures/src/memory-root.ts"];
  const [head] = repository(src, [
    Object.fromEntries(imported.map((path) => [path, "the commit's\n"])),
  ]) as [string];
  const env = { SWJ_COMMIT: head };
  expect(run(work, stubs(work, {}), checkoutStep, env).out).toContain("checkout-unchanged=0");
  for (const path of imported) {
    writeFileSync(join(src, path), "changed\n");
    const changed = run(work, stubs(work, {}), checkoutStep, env);
    expect(changed.out).toContain("checkout-unchanged=1");
    expect(changed.log("checkout-unchanged")).toContain(`M\t${path}`);
    git(src, "checkout", "--", path);
  }
});

test("a Job's checkout-unchanged step fails where a file git does not ignore is untracked under its paths, and names it", () => {
  const work = scratch("checkout-unchanged-untracked");
  const src = join(work, "src");
  mkdirSync(src);
  const [head] = repository(src, [
    { ".gitignore": "node_modules/\n", "packages/dispatch/e2e/harness-listeners.ts": "one\n" },
  ]) as [string];
  const env = { SWJ_COMMIT: head };
  mkdirSync(join(src, "packages", "dispatch", "node_modules"));
  writeFileSync(join(src, "packages", "dispatch", "node_modules", "installed.js"), "\n");
  expect(run(work, stubs(work, {}), checkoutStep, env).out).toContain("checkout-unchanged=0");
  writeFileSync(join(src, "packages", "dispatch", "e2e", "extra.ts"), "export {};\n");
  const added = run(work, stubs(work, {}), checkoutStep, env);
  expect(added.out).toContain("checkout-unchanged=1");
  expect(added.log("checkout-unchanged")).toContain("?? packages/dispatch/e2e/extra.ts");
});

test("a Job's checkout-unchanged step fails where its checkout's HEAD moved off the commit with the files", () => {
  const work = scratch("checkout-unchanged-head");
  const src = join(work, "src");
  mkdirSync(src);
  const [first, second] = repository(src, [
    { "packages/dispatch/e2e/run-server.sh": "the commit's\n" },
    { "packages/dispatch/e2e/run-server.sh": "a later commit's\n" },
  ]) as [string, string];
  const moved = run(work, stubs(work, {}), checkoutStep, { SWJ_COMMIT: first });
  expect(moved.out).toContain("checkout-unchanged=1");
  expect(moved.log("checkout-unchanged")).toContain("M\tpackages/dispatch/e2e/run-server.sh");
  expect(run(work, stubs(work, {}), checkoutStep, { SWJ_COMMIT: second }).out).toContain(
    "checkout-unchanged=0"
  );
});

/** The driver's check of the programs it runs, which refuses where one is not on PATH. */
const toolCheck = (() => {
  const check = /\nfor tool in kubectl [^\n]*\n[^\n]*\ndone\n/.exec(driver)?.[0];
  if (check === undefined) throw new Error("the driver holds no check of the programs it runs");
  return check;
})();

test("the driver refuses to run where timeout, which bounds each read of a Job's results, is not on PATH", () => {
  const work = scratch("tool-check");
  const tools = ["kubectl", "git", "gcloud", "bun", "tar", "sha256sum", "setsid"];
  /** The driver's check over a PATH of one directory that holds `programs`, each an empty file it
   *  may run. */
  const check = (name: string, programs: readonly string[]) => {
    const dir = join(work, name);
    mkdirSync(dir);
    for (const program of programs) writeFileSync(join(dir, program), "", { mode: 0o755 });
    const result = Bun.spawnSync(
      [
        Bun.which("bash") ?? "bash",
        "-c",
        `structural_witness_refuse() { echo "$*"; exit 2; }\n${toolCheck}echo "every program is there"`,
      ],
      { env: { PATH: dir }, stdout: "pipe", stderr: "pipe" }
    );
    return { code: result.exitCode, out: result.stdout.toString() + result.stderr.toString() };
  };
  expect(check("without-timeout", tools)).toEqual({ code: 2, out: "no timeout on PATH\n" });
  expect(check("with-timeout", [...tools, "timeout"])).toEqual({
    code: 0,
    out: "every program is there\n",
  });
});
