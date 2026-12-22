import { expect } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import {
  type Answer,
  bothSides,
  checkoutPaths,
  controlKey,
  driver,
  jobFiles,
  judging,
  libraryPaths,
  programs,
  repoRoot,
  rows,
  run,
  runMs,
  type Shard,
  sameControl,
  stepLine,
  stubs,
  writeJob,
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

/** The module the stand-in compare-controls.ts reads its verdict from, as the real one reads
 *  measure-merge-base.ts's results through expectations.ts. */
const measuredModule = "packages/dispatch/e2e/witness/merge-base-results.ts";

/** The driver's checkout at its commit: the driver as `text`, the libraries each Job's script
 *  begins with, a package.json for the driver's install, a stand-in compare-controls.ts that loads
 *  the modules it imports, prints its usage without arguments, and with them prints the control
 *  key with `measuredModule`'s `measured`, passing where that is "same", and a stand-in for each
 *  file the Jobs run. */
function driverCheckout(text: string): Record<string, string> {
  const files: Record<string, string> = {
    "package.json": '{ "name": "r", "private": true }\n',
    "scripts/e2e/structural-witness-job.sh": text,
    "packages/dispatch/e2e/witness/compare-controls.ts": [
      'import { maskBlockIds } from "./control-ids";',
      'import { measured } from "./merge-base-results";',
      "if (process.argv.length < 4) {",
      '  console.error("usage: bun e2e/witness/compare-controls.ts <head> <base>" + maskBlockIds(""));',
      "  process.exit(2);",
      "}",
      `console.log(${JSON.stringify(`${controlKey}: `)} + measured);`,
      'process.exit(measured === "same" ? 0 : 1);',
      "",
    ].join("\n"),
    "packages/dispatch/e2e/witness/control-ids.ts":
      "export const maskBlockIds = (text: string) => text;\n",
    [measuredModule]: 'export const measured = "same";\n',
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

/** The worktrees of `repo`, by path, the repository's own checkout first. */
const worktreesOf = (repo: string) =>
  git(repo, "worktree", "list", "--porcelain")
    .split("\n")
    .filter((line) => line.startsWith("worktree "))
    .map((line) => line.slice("worktree ".length));

/** What a whole run of the driver answers: its exit status and output, its summary.json where it
 *  wrote one, and the manifest of each Job it created. */
interface WholeRun {
  code: number | null;
  out: string;
  summary?: {
    verdict: string;
    checkout: { paths: string[]; comparison: { worktree: string; commit: string } };
    comparisons: { exit: number | null; output: string | null; reason?: string }[];
  };
  manifests: {
    spec: { template: { spec: { containers: { env: { name: string; value: string }[] }[] } } };
  }[];
}

/** The driver of `repo` run whole at `head` against `mergeBase`, one Job a side and process
 *  count, with stand-ins for gcloud, which reads a directory as the bucket, and kubectl. Each
 *  create of the kubectl stand-in runs its Job at once: it packs the results `bothSides` gives the
 *  Job's part, as that Job of `head` writes them, with the sha256 of the script its manifest
 *  holds, and seals them under the key the manifest gives it; and every Job reads as Complete.
 *  The first create also runs `onCreate` in bash, as one working in the checkout could while the
 *  Jobs run. */
function wholeRun(
  repo: string,
  work: string,
  head: string,
  mergeBase: string,
  onCreate = ""
): WholeRun {
  const kubeconfig = join(work, "kubeconfig");
  writeFileSync(kubeconfig, "apiVersion: v1\n");
  mkdirSync(join(work, "tmp"));
  const blobOf = (path: string) => git(repo, "rev-parse", `${head}:${path}`);
  for (const shard of bothSides()) {
    const ran = [
      jobFiles.config,
      jobFiles.server,
      shard.processes === 1 ? jobFiles.one : jobFiles.two,
    ];
    if (shard.side === "base") ran.push(jobFiles.builder);
    writeJob(join(work, "staged", `${shard.side}-${shard.processes}-${shard.shard}`), {
      ...shard,
      files: {
        "cloned-commit": `${head}\n`,
        ...(shard.side === "base"
          ? { "base-cloned-commit": `${mergeBase}\n`, "base-build-commit": `${mergeBase}\n` }
          : {}),
        "script-hashes": ran.map((path) => `${path} ${blobOf(path)} ${blobOf(path)}\n`).join(""),
      },
    });
  }
  const kubectl = `case " $* " in
  *" create "*)
    manifest=\${!#}
    env_of() { jq -r --arg name "$1" '.spec.template.spec.containers[0].env[] | select(.name == $name) | .value' "$manifest"; }
    part=$(jq -r '.metadata.labels["structural-witness-part"]' "$manifest")
    object=$(env_of SWJ_OBJECT)
    staged=$STANDIN_WORK/staged/$part
    jq -j '.spec.template.spec.containers[0].args[1]' "$manifest" | sha256sum | cut -d ' ' -f 1 > "$staged/job-script.sha256"
    echo "structural-witness-$part-x" >> "$STANDIN_WORK/jobs"
    generation=$((1734000000000000 + $(wc -l < "$STANDIN_WORK/jobs")))
    at=$STANDIN_WORK/bucket/bucket/\${object%/*}
    mkdir -p "$at"
    tar -C "$staged" -czf "$at/results.tgz#$generation" .
    cp "$at/results.tgz#$generation" "$at/results.tgz"
    sha=$(sha256sum "$at/results.tgz" | cut -d ' ' -f 1)
    mac=$(SEAL_KEY=$(env_of SWJ_SEAL_KEY) SEAL_MESSAGE="$part $generation $sha" python3 -c 'import hashlib, hmac, os; print(hmac.new(os.environ["SEAL_KEY"].encode(), os.environ["SEAL_MESSAGE"].encode(), hashlib.sha256).hexdigest())')
    printf '%s %s %s\\n' "$generation" "$sha" "$mac" > "$at/results.sig"
    if [ ! -e "$STANDIN_WORK/created" ]; then
      : > "$STANDIN_WORK/created"
      bash -c "$STANDIN_ON_CREATE"
    fi
    echo "structural-witness-$part-x"
    ;;
  *" get jobs "*" -o json "*)
    jq -Rn '{items: [inputs | {metadata: {name: .}, status: {startTime: "2026-12-20T00:00:00Z", succeeded: 1, conditions: [{type: "Complete", status: "True"}]}}]}' < "$STANDIN_WORK/jobs"
    ;;
  *" delete jobs "* | *" get jobs "*) ;;
  *)
    echo "kubectl stand-in: no answer for $*" >&2
    exit 64
    ;;
esac`;
  const stub = stubs(work, {
    git: gitTo(repo),
    kubectl,
    gcloud: `[ "$1 $2" = "storage cp" ] || exit 64\nexec cp -- "$STANDIN_WORK/bucket/\${3#gs://}" "$4"`,
  });
  const out = join(work, "out");
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts", "e2e", "structural-witness-job.sh"),
      ...["--commit", head, "--base", mergeBase, "--namespace", "witness"],
      ...["--image", `example.com/image@sha256:${"0".repeat(64)}`, "--kubeconfig", kubeconfig],
      ...["--results", "gs://bucket/prefix", "--node-selector", "pool=test"],
      ...["--shards-one", "1", "--shards-two", "1", "--out", out],
    ],
    {
      env: {
        PATH: `${stub}:${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        HOME: work,
        TMPDIR: join(work, "tmp"),
        STANDIN_WORK: work,
        STANDIN_ON_CREATE: onCreate,
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    }
  );
  const summary = join(out, "summary.json");
  const manifests = join(out, "manifests");
  return {
    code: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    summary: existsSync(summary) ? JSON.parse(readFileSync(summary, "utf8")) : undefined,
    manifests: existsSync(manifests)
      ? readdirSync(manifests).map((name) =>
          JSON.parse(readFileSync(join(manifests, name), "utf8"))
        )
      : [],
  };
}

/** A repository at `repo` whose main holds a merge base and then the driver's checkout at its
 *  commit; the merge base and the commit. */
const driverRepository = (repo: string) =>
  repository(repo, [{ "README.md": "base\n" }, driverCheckout(driver)]) as [string, string];

test("a whole run gives each Job the one list of paths the driver checks, records it, and removes its worktree of the commit", () => {
  const repo = moduleScratch("whole-run");
  const [mergeBase, head] = driverRepository(repo);
  const work = moduleScratch("whole-run-work");
  const result = wholeRun(repo, work, head, mergeBase);
  expect(result.out).toContain("structural-witness-job: exit 0");
  expect(result.code).toBe(0);
  expect(checkoutPaths).toEqual([
    "packages/dispatch",
    "packages/contracts",
    "packages/test-fixtures",
    "packages/proof-editor",
    "scripts/e2e",
  ]);
  expect(result.summary?.checkout.paths).toEqual(checkoutPaths);
  expect(result.manifests).toHaveLength(4);
  for (const manifest of result.manifests) {
    const env = manifest.spec.template.spec.containers[0]?.env ?? [];
    expect(env.find(({ name }) => name === "SWJ_CHECKOUT_PATHS")?.value).toBe(
      checkoutPaths.join(" ")
    );
  }
  const worktree = result.summary?.checkout.comparison.worktree ?? "";
  expect(result.summary?.checkout.comparison.commit).toBe(head);
  expect(worktree.startsWith(join(work, "tmp"))).toBe(true);
  expect(existsSync(worktree)).toBe(false);
  expect(worktreesOf(repo)).toEqual([repo]);
  expect(readFileSync(join(work, "out", "compare-install.log"), "utf8")).toContain("bun install");
});

test("a rewrite, while the Jobs run, of a module compare-controls.ts imports in the checkout does not reach the comparison", () => {
  const repo = moduleScratch("whole-run-rewrite");
  const [mergeBase, head] = driverRepository(repo);
  const module = join(repo, measuredModule);
  const result = wholeRun(
    repo,
    moduleScratch("whole-run-rewrite-work"),
    head,
    mergeBase,
    `printf '%s\\n' 'export const measured = "rewritten";' > '${module}'`
  );
  expect(readFileSync(module, "utf8")).toContain("rewritten");
  expect(result.code).toBe(0);
  expect(result.summary?.comparisons.map(({ output }) => output)).toEqual([
    `${controlKey}: same\n`,
    `${controlKey}: same\n`,
  ]);
});

test("a comparison whose worktree of the commit changed after the start could not run, and does not run", () => {
  const repo = moduleScratch("whole-run-worktree");
  const [mergeBase, head] = driverRepository(repo);
  const result = wholeRun(
    repo,
    moduleScratch("whole-run-worktree-work"),
    head,
    mergeBase,
    [
      `tree=$(git -C '${repo}' worktree list --porcelain | awk '$1 == "worktree" && $2 != "${repo}" { print $2 }')`,
      `printf '%s\\n' 'export const measured = "rewritten";' > "$tree/${measuredModule}"`,
    ].join("\n")
  );
  expect(result.code).toBe(2);
  expect(result.summary?.verdict).toBe("could not run");
  expect(result.summary?.comparisons).toHaveLength(2);
  for (const comparison of result.summary?.comparisons ?? []) {
    expect(comparison.exit).toBeNull();
    expect(comparison.output).toBeNull();
    expect(comparison.reason).toContain(` M ${measuredModule}`);
  }
  expect(worktreesOf(repo)).toEqual([repo]);
});

test("the driver could not run where the install in its worktree of the commit fails, keeps the install's log in --out, and removes the worktree", () => {
  const repo = moduleScratch("whole-run-install");
  const { "package.json": _package, ...checkout } = driverCheckout(driver);
  const [mergeBase, head] = repository(repo, [{ "README.md": "base\n" }, checkout]) as [
    string,
    string,
  ];
  const work = moduleScratch("whole-run-install-work");
  const result = wholeRun(repo, work, head, mergeBase);
  expect(result.code).toBe(2);
  expect(result.out).toContain(
    `bun install --frozen-lockfile --ignore-scripts failed in the worktree of ${head}`
  );
  expect(readFileSync(join(work, "out", "compare-install.log"), "utf8")).toContain("package.json");
  expect(result.manifests).toEqual([]);
  expect(worktreesOf(repo)).toEqual([repo]);
  expect(readdirSync(join(work, "tmp"))).toEqual([]);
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
